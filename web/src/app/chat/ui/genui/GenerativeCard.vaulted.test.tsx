import { beforeEach, describe, expect, it, vi } from "vitest";
import { act, cleanup as cleanupRender, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import GenerativeCard, { resetPendingHolds } from "./GenerativeCard";
import { buildSubmissionMessage, parseCardSpec, type CardSpec, type StoredBaseline } from "./model";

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
  baseline?: StoredBaseline,
  onLanded?: () => void,
) => void;

type OnSubmit = (
  message: string,
  onUnsent?: () => void,
  onHeld?: (c: string, sid: string, baseline?: StoredBaseline) => void,
  stillHeld?: () => boolean,
  model?: string,
  card?: { sameAnswer?: (content: string) => boolean; onLanded?: () => void },
) => Promise<boolean>;

const BASELINE: StoredBaseline = { after: 13, pending: 0 };

// Edits only the password and resends it while a turn is running: the chat
// queues it and reports the queue row (and what the history held before it).
async function resendNewPassword(messageId = 1) {
  const user = userEvent.setup();
  const onSubmit = vi.fn<OnSubmit>(async (_m, _u, onHeld) => {
    onHeld?.("conv1", "sub-1", BASELINE);
    return true;
  });
  const view = render(<GenerativeCard cardId="pw" spec={portal} submission={answer(messageId)} onSubmit={onSubmit} />);
  await user.click(screen.getByRole("button", { name: "Edit and resend" }));
  const box = screen.getByLabelText(/Password/);
  await user.clear(box);
  await user.type(box, "hunter3");
  await user.click(screen.getByRole("button", { name: "Connect" }));
  expect(await screen.findByTestId("genui-awaiting")).toBeTruthy();
  const [sent, onUnsent, , , , card] = onSubmit.mock.calls[0];
  return { view, sent, onUnsent: onUnsent!, onLanded: card?.onLanded };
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

describe("a password resend still waiting in the queue", () => {
  // Scrolled out of the virtualized transcript and back before it drained:
  // the transcript still shows the answer before it, which reads exactly
  // like the resend once stored. The edit session (its draft: Edit mode, the
  // fields changed, the server errors already answered; never the password,
  // which a draft does not keep) must survive, and stay open if the send is
  // dropped.
  it("keeps the edit open through a remount, and open if the send never arrives", async () => {
    const { view, onUnsent } = await resendNewPassword();
    view.unmount();
    render(<GenerativeCard cardId="pw" spec={portal} submission={answer(1)} onSubmit={() => {}} />);
    // Held, and shown as held: that line renders only under Edit.
    expect(screen.getByTestId("genui-awaiting")).toBeTruthy();
    // Removed from the queue: the chat reports it never arrived.
    await act(async () => onUnsent());
    expect(screen.getByText("Not sent. Try again.")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Cancel edit" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Connect" })).toBeTruthy();
  });

  // A transcript reload gives every message a new local id, so the answer
  // shown reappears as a "new" message with the same stored values. That is
  // not the queued resend arriving.
  it("keeps holding when the answer before it reappears under a new id", async () => {
    const { view } = await resendNewPassword();
    view.rerender(<GenerativeCard cardId="pw" spec={portal} submission={answer(5)} onSubmit={() => {}} />);
    view.unmount();
    render(<GenerativeCard cardId="pw" spec={portal} submission={answer(5)} onSubmit={() => {}} />);
    expect(screen.getByTestId("genui-awaiting")).toBeTruthy();
  });

  // The same reload on the card still on screen. A live message's id is
  // larger than any a reload gives, so the answer comes back under a SMALLER
  // id, which must not read as a rollback either. The hold still answers
  // the chat: dropped from the queue, the card says so and the edit is open.
  it("keeps holding, still mounted, when the answer comes back under a smaller id", async () => {
    const live = 1_700_000_000_000;
    const { view, onUnsent } = await resendNewPassword(live);
    view.rerender(<GenerativeCard cardId="pw" spec={portal} submission={answer(5)} onSubmit={() => {}} />);
    expect(screen.getByTestId("genui-awaiting")).toBeTruthy();
    await act(async () => onUnsent());
    expect(screen.getByText("Not sent. Try again.")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Cancel edit" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Connect" })).toBeTruthy();
  });
});

describe("a password resend that failed outright", () => {
  // Sent directly (no turn running) and refused: the transcript showed the
  // optimistic answer, then withdrew it. The editor must reopen, not lock on
  // the answer before it as if the resend were that answer.
  it("reopens the editor", async () => {
    const user = userEvent.setup();
    let finish: (sent: boolean) => void = () => {};
    const onSubmit = vi.fn<OnSubmit>(() => new Promise<boolean>((resolve) => (finish = resolve)));
    const view = render(<GenerativeCard cardId="pw" spec={portal} submission={answer(1)} onSubmit={onSubmit} />);
    await user.click(screen.getByRole("button", { name: "Edit and resend" }));
    const box = screen.getByLabelText(/Password/);
    await user.clear(box);
    await user.type(box, "hunter3");
    await user.click(screen.getByRole("button", { name: "Connect" }));
    expect(onSubmit).toHaveBeenCalledTimes(1);
    const optimistic = { cardId: "pw", actionId: "go", values: { user: "ann", password: "hunter3" }, messageId: 2 };
    view.rerender(<GenerativeCard cardId="pw" spec={portal} submission={optimistic} onSubmit={onSubmit} />);
    expect(screen.queryByRole("button", { name: "Cancel edit" })).toBeNull();
    // Refused: the optimistic answer is withdrawn, then the send reports it.
    view.rerender(<GenerativeCard cardId="pw" spec={portal} submission={answer(1)} onSubmit={onSubmit} />);
    await act(async () => finish(false));
    expect(screen.getByText("Not sent. Try again.")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Cancel edit" })).toBeTruthy();
  });
});

describe("a password resend that drained into the transcript", () => {
  it("is released once the chat reports it landed, even while the card is unmounted", async () => {
    const { view, onLanded } = await resendNewPassword();
    expect(onLanded).toBeTypeOf("function");
    // Scrolled out of view while it drained; the queue watcher finds it.
    view.unmount();
    act(() => onLanded?.());
    render(<GenerativeCard cardId="pw" spec={portal} submission={answer(2)} onSubmit={() => {}} />);
    expect(screen.queryByTestId("genui-awaiting")).toBeNull();
    expect(screen.queryByRole("button", { name: "Cancel edit" })).toBeNull();
    expect(screen.getByRole("button", { name: "Edit and resend" })).toBeTruthy();
    expect(window.localStorage.getItem("fleet.genui.pending.pw")).toBeNull();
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
    // The watch carries what the history held before the send.
    expect(onResumeHeld.mock.calls[0][5]).toEqual(BASELINE);
    expect(landed).toBeTypeOf("function");
    await act(async () => landed?.());
    expect(screen.queryByTestId("genui-awaiting")).toBeNull();
    expect(screen.queryByText("Not sent. Try again.")).toBeNull();
    expect(window.localStorage.getItem("fleet.genui.pending.pw")).toBeNull();
    // Answered on screen: the edit the hold kept open is over.
    expect(screen.queryByRole("button", { name: "Cancel edit" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Connect" })).toBeNull();
    expect(screen.getByRole("button", { name: "Edit and resend" })).toBeTruthy();
    // Remounted: still answered, not reopened for editing.
    cleanupRender();
    render(<GenerativeCard cardId="pw" spec={portal} submission={answer(2)} onSubmit={() => {}} />);
    expect(screen.queryByTestId("genui-awaiting")).toBeNull();
    expect(screen.queryByRole("button", { name: "Cancel edit" })).toBeNull();
  });
});

describe("a password resend sent directly", () => {
  // No turn was running: the chat sends it and reports it landed as soon as
  // its turn starts. The turn then echoes the stored copy, which reads
  // exactly like the answer before it, while it is still running. Scrolled
  // away and back (or reloaded) mid-turn, the card is answered, not held.
  it("is answered, not held, once its turn has started", async () => {
    const user = userEvent.setup();
    let finish: (sent: boolean) => void = () => {};
    const onSubmit = vi.fn<OnSubmit>((_m, _u, _h, _s, _model, card) => {
      card?.onLanded?.();
      return new Promise<boolean>((resolve) => (finish = resolve));
    });
    const view = render(<GenerativeCard cardId="pw" spec={portal} submission={answer(1)} onSubmit={onSubmit} />);
    await user.click(screen.getByRole("button", { name: "Edit and resend" }));
    const box = screen.getByLabelText(/Password/);
    await user.clear(box);
    await user.type(box, "hunter3");
    await user.click(screen.getByRole("button", { name: "Connect" }));
    const optimistic = { cardId: "pw", actionId: "go", values: { user: "ann", password: "hunter3" }, messageId: 2 };
    view.rerender(<GenerativeCard cardId="pw" spec={portal} submission={optimistic} onSubmit={onSubmit} />);
    // The echo: the same message, now as stored.
    view.rerender(<GenerativeCard cardId="pw" spec={portal} submission={answer(2)} onSubmit={onSubmit} />);
    view.unmount();
    render(<GenerativeCard cardId="pw" spec={portal} submission={answer(2)} onSubmit={onSubmit} />);
    expect(screen.queryByTestId("genui-awaiting")).toBeNull();
    expect(screen.getByRole("button", { name: "Edit and resend" })).toBeTruthy();
    expect(window.localStorage.getItem("fleet.genui.pending.pw")).toBeNull();
    await act(async () => finish(true));
  });
});

describe("a card's first answer, queued, reported landed before the transcript shows it", () => {
  // The page loaded before the queued answer drained; the chat then finds
  // its stored copy, but the transcript has not been reloaded yet. Opening
  // the card now would offer a blank form over an answer that already ran.
  it("stays held until the transcript shows the answer", async () => {
    const user = userEvent.setup();
    const onSubmit = vi.fn<OnSubmit>(async (_m, _u, onHeld) => {
      onHeld?.("conv1", "sub-1", BASELINE);
      return true;
    });
    render(<GenerativeCard cardId="pw" spec={portal} onSubmit={onSubmit} />);
    await user.type(screen.getByLabelText(/User/), "ann");
    await user.type(screen.getByLabelText(/Password/), "hunter2");
    await user.click(screen.getByRole("button", { name: "Connect" }));
    expect(await screen.findByTestId("genui-awaiting")).toBeTruthy();
    reloadWithHold();
    let landed: (() => void) | undefined;
    const onResumeHeld = vi.fn<OnResumeHeld>((...args) => {
      landed = args[6];
    });
    const view = render(<GenerativeCard cardId="pw" spec={portal} onSubmit={onSubmit} onResumeHeld={onResumeHeld} />);
    expect(screen.getByTestId("genui-awaiting")).toBeTruthy();
    await act(async () => landed?.());
    // Still held: no blank form to answer again.
    expect(screen.getByTestId("genui-awaiting")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Connect" })).toBeNull();
    // The transcript catches up.
    view.rerender(<GenerativeCard cardId="pw" spec={portal} submission={answer(3)} onSubmit={onSubmit} onResumeHeld={onResumeHeld} />);
    expect(screen.queryByTestId("genui-awaiting")).toBeNull();
    expect(screen.getByRole("button", { name: "Edit and resend" })).toBeTruthy();
  });
});

describe("a password resend whose response was lost after it already ran", () => {
  // A turn was running, so the resend went to the queue, and the response
  // never came back. By the time the chat asked, it had run: the chat
  // reports it sent, without a hold. The answer on screen reads exactly like
  // it, so the edit it was typed in is over: no open editor, and no typed
  // password left in a live form, while the transcript reloads.
  it("closes the editor", async () => {
    const user = userEvent.setup();
    const onSubmit = vi.fn<OnSubmit>(async () => true);
    render(<GenerativeCard cardId="pw" spec={portal} submission={answer(1)} onSubmit={onSubmit} />);
    await user.click(screen.getByRole("button", { name: "Edit and resend" }));
    const box = screen.getByLabelText(/Password/);
    await user.clear(box);
    await user.type(box, "hunter3");
    await user.click(screen.getByRole("button", { name: "Connect" }));
    expect(onSubmit).toHaveBeenCalledTimes(1);
    expect(screen.queryByTestId("genui-awaiting")).toBeNull();
    expect(screen.queryByRole("button", { name: "Cancel edit" })).toBeNull();
    expect(screen.getByRole("button", { name: "Edit and resend" })).toBeTruthy();
    expect((screen.getByLabelText(/Password/) as HTMLInputElement).value).not.toBe("hunter3");
  });
});

describe("the same card open in a second tab", () => {
  // The sending tab writes its hold before the POST and adds the queue
  // watch once the server queues it. The other tab sees two storage events;
  // the second is the one that lets it watch the queue row itself, which
  // matters once the sending tab is closed.
  it("watches the queued send once the sending tab names its queue row", async () => {
    await resendNewPassword();
    const full = JSON.parse(window.localStorage.getItem("fleet.genui.pending.pw") ?? "null");
    expect(full?.watch).toBeTruthy();
    const { watch: _watch, ...beforePost } = full;
    void _watch;
    cleanupRender();
    resetPendingHolds();
    window.localStorage.clear();
    const onResumeHeld = vi.fn<OnResumeHeld>();
    render(<GenerativeCard cardId="pw" spec={portal} submission={answer(1)} onSubmit={() => {}} onResumeHeld={onResumeHeld} />);
    const write = (value: unknown) =>
      act(() => {
        const v = JSON.stringify({ ...(value as object), send: "other-tab-1" });
        window.localStorage.setItem("fleet.genui.pending.pw", v);
        window.dispatchEvent(new StorageEvent("storage", { key: "fleet.genui.pending.pw", newValue: v }));
      });
    write(beforePost);
    // Held, but not yet queued: nothing to watch.
    expect(onResumeHeld).not.toHaveBeenCalled();
    write(full);
    expect(onResumeHeld).toHaveBeenCalledTimes(1);
    expect(onResumeHeld.mock.calls[0][2]).toBe("sub-1");
  });
});
