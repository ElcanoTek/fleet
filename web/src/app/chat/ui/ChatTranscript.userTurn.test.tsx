import { useRef, useState } from "react";
import { describe, expect, it } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import {
  truncateUserPreview,
  USER_BUBBLE_COLLAPSE_CHARS,
  USER_BUBBLE_PREVIEW_CHARS,
  UserTurn,
} from "./ChatTranscript";
import type { Message } from "./history";
import { buildReplyMessage, buildSubmissionMessage } from "./genui/model";

// QA finding #6. The injected "Shared file library (files your administrator
// published…)" block used to render inside the user's own bubble, so the
// transcript claimed the user had typed it. The bubble now holds only what
// they typed; the injected suffix hangs off the turn as a collapsed note.

const TYPED = "what is the CPM by channel?";
const INJECTED =
  "\n\n---\n**Shared file library (files your administrator published):**\n- `rate_card.csv` (12 KiB)\n";

const turn = (over: Partial<Message> = {}): Message => ({
  id: 1,
  role: "user",
  content: TYPED,
  state: "done",
  ...over,
});

const renderTurn = (message: Message) =>
  render(
    <UserTurn
      message={message}
      isLastUser={false}
      isStreaming={false}
      editRequestSignal={0}
      onResend={() => {}}
    />,
  );

describe("UserTurn", () => {
  it("keeps the bubble to what the user typed and puts injected context outside it", () => {
    renderTurn(turn({ injectedContext: INJECTED }));

    const bubble = screen.getByTestId("user-message-bubble");
    expect(bubble).toHaveTextContent(TYPED);
    expect(bubble.textContent).not.toContain("Shared file library");

    const note = screen.getByRole("button", { name: /Context fleet added/ });
    expect(bubble.contains(note)).toBe(false);
    expect(note).toHaveAttribute("aria-expanded", "false");
    // Present in the turn, just not in the bubble.
    const context = screen.getByText(/Shared file library/);
    expect(bubble.contains(context)).toBe(false);
    expect(context).not.toBeVisible();
  });

  it("renders no note at all for a turn with nothing injected", () => {
    renderTurn(turn());
    expect(screen.getByTestId("user-message-bubble")).toHaveTextContent(TYPED);
    expect(
      screen.queryByRole("button", { name: /Context fleet added/ }),
    ).toBeNull();
  });

  // Rows written before migration 056 keep the blocks inside content.text and
  // carry no injected_context. They must render exactly as they always did —
  // no note, and no half-parsed text.
  it("leaves a legacy row exactly as it was", () => {
    const legacy = `${TYPED}\n\n---\n**User attached files:**\n- \`spend.csv\``;
    renderTurn(turn({ content: legacy }));
    const bubble = screen.getByTestId("user-message-bubble");
    expect(bubble).toHaveTextContent(/what is the CPM by channel\?/);
    expect(bubble).toHaveTextContent(/User attached files/);
    expect(
      screen.queryByRole("button", { name: /Context fleet added/ }),
    ).toBeNull();
  });
});

describe("UserTurn's edit hint", () => {
  // The hint shows "↵ to send"; a screen reader has no reliable name for the
  // glyph, so it is hidden from one and the key is named in words instead.
  it("names the send key in words and hides the glyph", () => {
    render(
      <UserTurn
        message={turn()}
        isLastUser
        isStreaming={false}
        editRequestSignal={0}
        onResend={() => {}}
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: "Edit" }));
    const glyph = screen.getByText("↵");
    expect(glyph).toHaveAttribute("aria-hidden", "true");
    const hint = glyph.closest("kbd");
    expect(hint).not.toBeNull();
    expect(hint!.querySelector(".sr-only")?.textContent).toBe("Enter");
  });
});

describe("UserTurn for a card answer the server refused", () => {
  it("says it was not sent instead of reading as submitted", () => {
    const sub = buildSubmissionMessage("c1", "go", { n: "x" });
    const view = renderTurn(turn({ content: sub, notSent: true }));
    expect(screen.getByTestId("genui-not-sent")).toBeTruthy();
    view.unmount();
    renderTurn(turn({ content: sub }));
    expect(screen.queryByTestId("genui-not-sent")).toBeNull();
  });

  it("marks a refused quick reply too", () => {
    renderTurn(turn({ content: buildReplyMessage("c1", "nah", "Never mind"), notSent: true }));
    expect(screen.getByTestId("genui-not-sent")).toBeTruthy();
  });

  it("collapses huge pasted user messages by default and toggles full text on demand", async () => {
    const tailMarker = "TAIL_BUNDLE_MARKER_999";
    const hugePaste =
      "What about this one? Does it match the depop custom list?\n" +
      "com.samsung.tv.bundle_id_1234.".repeat(200) +
      tailMarker;
    expect(hugePaste.length).toBeGreaterThan(USER_BUBBLE_COLLAPSE_CHARS);

    renderTurn(turn({ content: hugePaste }));

    const bubble = await screen.findByTestId("user-message-bubble");
    expect(bubble.textContent?.length).toBeLessThanOrEqual(
      USER_BUBBLE_PREVIEW_CHARS + 10,
    );
    expect(bubble.textContent).not.toContain(tailMarker);

    const toggle = screen.getByTestId("user-message-expand");
    expect(toggle).toHaveTextContent(/Show full message/);
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    expect(toggle).toHaveAttribute("aria-controls", bubble.getAttribute("id"));
    expect(bubble.contains(toggle)).toBe(false);

    fireEvent.click(toggle);
    expect(bubble.textContent).toContain(tailMarker);
    expect(toggle).toHaveTextContent("Show less");
    expect(toggle).toHaveAttribute("aria-expanded", "true");

    fireEvent.click(toggle);
    expect(bubble.textContent).not.toContain(tailMarker);
    expect(toggle).toHaveAttribute("aria-expanded", "false");
  });

  it("never splits a UTF-16 surrogate pair when truncating a preview", () => {
    // Place an astral-plane emoji (2 UTF-16 code units) spanning index 1199..1200.
    const prefix = "a".repeat(USER_BUBBLE_PREVIEW_CHARS - 1);
    const emoji = "🚀";
    const text = prefix + emoji + "b".repeat(USER_BUBBLE_COLLAPSE_CHARS);
    const preview = truncateUserPreview(text, USER_BUBBLE_PREVIEW_CHARS);
    expect(preview).toBe(`${prefix}…`);
    // Ensure no lone surrogate exists in the preview string.
    expect(/[\uD800-\uDFFF]/.test(preview)).toBe(false);
  });
});

// A resend starts a new turn, and the editor goes with the focus in it: the
// turn is dropped and drawn again as the new one, with Edit hidden until it is
// done. From the keyboard the focus goes on to the composer; a tap leaves it,
// so a phone's keyboard does not open.
describe("UserTurn's Resend", () => {
  function Chat() {
    const composerRef = useRef<HTMLTextAreaElement | null>(null);
    const [resent, setResent] = useState<string | null>(null);
    return (
      <>
        {resent === null ? (
          <UserTurn
            key="before"
            message={turn()}
            isLastUser
            isStreaming={false}
            editRequestSignal={0}
            onResend={setResent}
            composerRef={composerRef}
          />
        ) : (
          <UserTurn key="after" message={turn({ id: 2, content: resent })} isLastUser isStreaming editRequestSignal={0} />
        )}
        <textarea aria-label="Message" ref={composerRef} />
      </>
    );
  }
  function edit() {
    render(<Chat />);
    fireEvent.click(screen.getByRole("button", { name: "Edit" }));
    const field = screen.getByDisplayValue(TYPED);
    fireEvent.change(field, { target: { value: `${TYPED} by region` } });
    return field;
  }
  const composer = () => screen.getByRole("textbox", { name: "Message" });

  it("from the keyboard, leaves the focus in the composer; a tap leaves it alone", async () => {
    // Enter in the editor.
    fireEvent.keyDown(edit(), { key: "Enter" });
    await waitFor(() => expect(document.activeElement).toBe(composer()));
    cleanup();

    // Resend pressed with a key: a click with no pointer count.
    edit();
    fireEvent.click(screen.getByRole("button", { name: "Resend" }), { detail: 0 });
    await waitFor(() => expect(document.activeElement).toBe(composer()));
    cleanup();

    // A tap.
    edit();
    fireEvent.click(screen.getByRole("button", { name: "Resend" }), { detail: 1 });
    expect(screen.queryByRole("button", { name: "Resend" })).toBeNull();
    await new Promise((r) => setTimeout(r, 0));
    expect(document.activeElement).not.toBe(composer());
  });
});

// Resend re-sends through the same gate as the composer: while the chat's
// model is unavailable (or a turn is running) it is refused. The editor must
// then stay open with what the person wrote, as the composer keeps its text
// behind a disabled Send. It used to close, and the reset that restores the
// original on leaving edit mode threw the edit away for good (F-225).
describe("UserTurn's Resend while sending is blocked", () => {
  const EDITED = `${TYPED} by region`;
  function Blockable({
    blocked,
    last = true,
    onResendMessage,
  }: {
    blocked: boolean;
    last?: boolean;
    onResendMessage: (id: number, edited: string) => void;
  }) {
    return (
      <UserTurn
        message={turn()}
        isLastUser={last}
        isStreaming={false}
        resendBlocked={blocked}
        editRequestSignal={0}
        onResendMessage={onResendMessage}
      />
    );
  }

  it("keeps the editor and the edit, and sends it once sending is allowed again", () => {
    const sent: Array<[number, string]> = [];
    const onResendMessage = (id: number, edited: string) => {
      sent.push([id, edited]);
    };
    const { rerender } = render(<Blockable blocked onResendMessage={onResendMessage} />);
    fireEvent.click(screen.getByRole("button", { name: "Edit" }));
    fireEvent.change(screen.getByDisplayValue(TYPED), { target: { value: EDITED } });

    // Enter and the button are both refused, and nothing is sent.
    fireEvent.keyDown(screen.getByDisplayValue(EDITED), { key: "Enter" });
    expect(screen.getByRole("button", { name: "Resend" })).toBeDisabled();
    fireEvent.click(screen.getByRole("button", { name: "Resend" }));
    expect(sent).toEqual([]);
    expect(screen.getByDisplayValue(EDITED)).toBeInTheDocument();

    // The model is fixed: the same edit goes out.
    rerender(<Blockable blocked={false} onResendMessage={onResendMessage} />);
    expect(screen.getByDisplayValue(EDITED)).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Resend" }));
    expect(sent).toEqual([[1, EDITED]]);
    expect(screen.queryByRole("button", { name: "Resend" })).toBeNull();
  });

  // Held open while a newer turn ran: Edit re-sends only the last prompt (the
  // server deletes the last user turn), so this one can no longer go, even
  // with sending allowed. The edit stays to copy or cancel.
  it("does not send an edit held open once a newer turn has arrived", () => {
    const sent: Array<[number, string]> = [];
    const onResendMessage = (id: number, edited: string) => {
      sent.push([id, edited]);
    };
    const { rerender } = render(<Blockable blocked onResendMessage={onResendMessage} />);
    fireEvent.click(screen.getByRole("button", { name: "Edit" }));
    fireEvent.change(screen.getByDisplayValue(TYPED), { target: { value: EDITED } });

    rerender(<Blockable blocked={false} last={false} onResendMessage={onResendMessage} />);
    expect(screen.getByRole("button", { name: "Resend" })).toBeDisabled();
    fireEvent.keyDown(screen.getByDisplayValue(EDITED), { key: "Enter" });
    fireEvent.click(screen.getByRole("button", { name: "Resend" }));
    expect(sent).toEqual([]);
    expect(screen.getByDisplayValue(EDITED)).toBeInTheDocument();
  });
});
