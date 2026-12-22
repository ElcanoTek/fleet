import { beforeEach, describe, expect, it, vi } from "vitest";
import { act, cleanup as cleanupRender, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import GenerativeCard, { resetPendingHolds } from "./GenerativeCard";
import { buildSubmissionMessage, parseCardSpec, type CardSpec } from "./model";

// "Edit and resend" on a card answer with a password field, changing only the
// password. The server stores every answer to this card with the password
// vaulted ("$secret:password", the JSON re-encoded with sorted keys), so the
// resend's stored copy reads exactly like the answer before it.

beforeEach(() => {
  resetPendingHolds();
  window.localStorage.clear();
});

function spec(o: unknown): CardSpec {
  const s = parseCardSpec(JSON.stringify(o));
  if (!s) throw new Error("bad spec");
  return s;
}

const portal = spec({
  title: "Portal",
  components: [
    { type: "text_input", id: "user", label: "User" },
    { type: "text_input", id: "password", label: "Password", format: "password" },
  ],
  actions: [{ id: "go", label: "Connect" }],
});

// The transcript's answer, as the server stored it.
const stored = { password: "$secret:password", user: "ann" };
const storedText = buildSubmissionMessage("pw", "go", stored);
const answer = (messageId: number) => ({ cardId: "pw", actionId: "go", values: { ...stored }, messageId });

type OnResumeHeld = (
  conv: string,
  matches: (t: string) => boolean,
  sid: string,
  onUnsent: () => void,
  stillHeld?: () => boolean,
  after?: number,
  onLanded?: () => void,
) => void;

// Edits only the password and resends it while a turn is running: the chat
// queues it and reports the queue row (and the last stored message before it).
async function resendNewPassword() {
  const user = userEvent.setup();
  const onSubmit = vi.fn(
    async (_m: string, _u?: () => void, onHeld?: (c: string, sid: string, after?: number) => void) => {
      onHeld?.("conv1", "sub-1", 13);
      return true;
    },
  );
  const view = render(<GenerativeCard cardId="pw" spec={portal} submission={answer(1)} onSubmit={onSubmit} />);
  await user.click(screen.getByRole("button", { name: "Edit and resend" }));
  const box = screen.getByLabelText(/Password/);
  await user.clear(box);
  await user.type(box, "hunter3");
  await user.click(screen.getByRole("button", { name: "Connect" }));
  expect(await screen.findByTestId("genui-awaiting")).toBeTruthy();
  return { view, sent: onSubmit.mock.calls[0][0] };
}

// A later page load finds the hold in storage, set by an earlier one.
function reloadWithHold() {
  cleanupRender();
  resetPendingHolds();
  const hold = JSON.parse(window.localStorage.getItem("fleet.genui.pending.pw") ?? "null");
  expect(hold).not.toBeNull();
  window.localStorage.setItem("fleet.genui.pending.pw", JSON.stringify({ ...hold, send: "earlier-1" }));
}

describe("a held password resend resumed after a page load", () => {
  it("recognises the server's stored copy of the answer it holds", async () => {
    const { sent } = await resendNewPassword();
    reloadWithHold();
    const onResumeHeld = vi.fn<OnResumeHeld>();
    // The resend has not reached the transcript yet: the card is still held,
    // and asks the chat to watch its queue row again.
    render(<GenerativeCard cardId="pw" spec={portal} submission={answer(1)} onSubmit={() => {}} onResumeHeld={onResumeHeld} />);
    expect(onResumeHeld).toHaveBeenCalledTimes(1);
    const matches = onResumeHeld.mock.calls[0][1];
    expect(matches(sent)).toBe(true);
    // What the history holds once the queued resend drains.
    expect(matches(storedText)).toBe(true);
    // Another answer is not this one.
    expect(matches(buildSubmissionMessage("pw", "go", { password: "$secret:password", user: "bob" }))).toBe(false);
    expect(matches("connect the portal")).toBe(false);
  });
});

describe("a password resend that drained into the transcript", () => {
  it("leaves the card answered when it remounts on the same page", async () => {
    const { view } = await resendNewPassword();
    // The queued resend drained: a new message, stored like the one before.
    view.rerender(<GenerativeCard cardId="pw" spec={portal} submission={answer(2)} onSubmit={() => {}} />);
    expect(screen.queryByTestId("genui-awaiting")).toBeNull();
    // Scrolled out of the virtualized transcript and back.
    view.unmount();
    render(<GenerativeCard cardId="pw" spec={portal} submission={answer(2)} onSubmit={() => {}} />);
    expect(screen.queryByTestId("genui-awaiting")).toBeNull();
    expect(screen.queryByRole("button", { name: "Cancel edit" })).toBeNull();
    expect(screen.getByRole("button", { name: "Edit and resend" })).toBeTruthy();
  });

  it("is released quietly after a page load once the chat finds it landed", async () => {
    await resendNewPassword();
    // The tab closed before the resend drained; the page loads after it did.
    reloadWithHold();
    let landed: (() => void) | undefined;
    const onResumeHeld = vi.fn<OnResumeHeld>((...args) => {
      landed = args[6];
    });
    render(<GenerativeCard cardId="pw" spec={portal} submission={answer(2)} onSubmit={() => {}} onResumeHeld={onResumeHeld} />);
    // The watch carries the last stored message before the send.
    expect(onResumeHeld.mock.calls[0][5]).toBe(13);
    expect(landed).toBeTypeOf("function");
    await act(async () => landed?.());
    expect(screen.queryByTestId("genui-awaiting")).toBeNull();
    expect(screen.queryByText("Not sent. Try again.")).toBeNull();
    expect(window.localStorage.getItem("fleet.genui.pending.pw")).toBeNull();
    // Remounted: still answered, not reopened for editing.
    cleanupRender();
    render(<GenerativeCard cardId="pw" spec={portal} submission={answer(2)} onSubmit={() => {}} />);
    expect(screen.queryByTestId("genui-awaiting")).toBeNull();
    expect(screen.queryByRole("button", { name: "Cancel edit" })).toBeNull();
  });
});
