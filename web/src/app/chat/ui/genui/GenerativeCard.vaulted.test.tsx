import { beforeEach, describe, expect, it, vi } from "vitest";
import { act, cleanup as cleanupRender, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import GenerativeCard, { resetPendingHolds } from "./GenerativeCard";
import { noteRetryHold, parseCardSpec, RESEND_EVENT, type CardSpec, type ResendDetail } from "./model";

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
const answer = (messageId: number) => ({ cardId: "pw", actionId: "go", values: { ...stored }, messageId });

type OnResumeHeld = (
  conv: string,
  sid: string,
  onUnsent: () => void,
  stillHeld?: () => boolean,
  onLanded?: () => void,
  bySubmission?: boolean,
) => void;

type OnSubmit = (
  message: string,
  onUnsent?: () => void,
  onHeld?: (c: string, sid: string) => void,
  stillHeld?: () => boolean,
  model?: string,
  card?: { inputId?: string; onInputId?: (inputId: string) => void; onLanded?: () => void },
) => Promise<boolean>;

// Edits only the password and resends it while a turn is running: the chat
// queues it and reports where the server is asked about it (its input_id).
async function resendNewPassword(messageId = 1) {
  const user = userEvent.setup();
  const onSubmit = vi.fn<OnSubmit>(async (_m, _u, onHeld, _s, _model, card) => {
    onHeld?.("conv1", card?.inputId ?? "");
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
  return { view, sent, onUnsent: onUnsent!, onLanded: card?.onLanded, inputId: card?.inputId ?? "", onSubmit };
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
  // Nothing on screen can tell the resend's stored copy from the answer
  // before it: the page asks the server about the send by its own input_id.
  it("asks the server about its own input_id", async () => {
    const { inputId } = await resendNewPassword();
    expect(inputId).not.toBe("");
    reloadWithHold();
    const onResumeHeld = vi.fn<OnResumeHeld>();
    render(<GenerativeCard cardId="pw" spec={portal} submission={answer(1)} onSubmit={() => {}} onResumeHeld={onResumeHeld} />);
    expect(onResumeHeld).toHaveBeenCalledTimes(1);
    expect(onResumeHeld.mock.calls[0].slice(0, 2)).toEqual(["conv1", inputId]);
  });

  // The server never got it: the card says so. Try again is a new send: the
  // server settled the first as not run, and after a reload nothing tells
  // a changed password from the same one (a password is never stored), so
  // it never reuses an id from before the reload.
  it("takes a new input_id when sent again after a reload", async () => {
    const user = userEvent.setup();
    const { inputId } = await resendNewPassword();
    reloadWithHold();
    let unsent: (() => void) | undefined;
    const onResumeHeld = vi.fn<OnResumeHeld>((...args) => {
      unsent = args[2];
    });
    const onSubmit = vi.fn<OnSubmit>(async () => true);
    render(<GenerativeCard cardId="pw" spec={portal} submission={answer(1)} onSubmit={onSubmit} onResumeHeld={onResumeHeld} />);
    await act(async () => unsent?.());
    expect(screen.getByText("Not sent. Try again.")).toBeTruthy();
    const box = screen.getByLabelText(/Password/);
    await user.clear(box);
    await user.type(box, "hunter3");
    await user.click(screen.getByRole("button", { name: "Connect" }));
    expect(onSubmit).toHaveBeenCalledTimes(1);
    expect(onSubmit.mock.calls[0][5]?.inputId).toBeTruthy();
    expect(onSubmit.mock.calls[0][5]?.inputId).not.toBe(inputId);
  });

  // A different answer is a new send, with a new id.
  it("takes a new input_id for a different answer", async () => {
    const user = userEvent.setup();
    const { inputId } = await resendNewPassword();
    reloadWithHold();
    let unsent: (() => void) | undefined;
    const onResumeHeld = vi.fn<OnResumeHeld>((...args) => {
      unsent = args[2];
    });
    const onSubmit = vi.fn<OnSubmit>(async () => true);
    render(<GenerativeCard cardId="pw" spec={portal} submission={answer(1)} onSubmit={onSubmit} onResumeHeld={onResumeHeld} />);
    await act(async () => unsent?.());
    await user.clear(screen.getByLabelText(/User/));
    await user.type(screen.getByLabelText(/User/), "bob");
    await user.type(screen.getByLabelText(/Password/), "hunter3");
    await user.click(screen.getByRole("button", { name: "Connect" }));
    expect(onSubmit.mock.calls[0][5]?.inputId).toBeTruthy();
    expect(onSubmit.mock.calls[0][5]?.inputId).not.toBe(inputId);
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
      landed = args[4];
    });
    render(<GenerativeCard cardId="pw" spec={portal} submission={answer(2)} onSubmit={() => {}} onResumeHeld={onResumeHeld} />);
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
      onHeld?.("conv1", "sub-1");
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
      landed = args[4];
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
  // reports it landed before the send resolves, without a hold. The answer on screen reads exactly like
  // it, so the edit it was typed in is over: no open editor, and no typed
  // password left in a live form, while the transcript reloads.
  it("closes the editor", async () => {
    const user = userEvent.setup();
    const onSubmit = vi.fn<OnSubmit>(async (_m, _u, _h, _s, _model, card) => {
      card?.onLanded?.();
      return true;
    });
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
    expect(onResumeHeld.mock.calls[0][1]).toBe(full.watch.input);
  });
});

// agy on 08e92e55, P2 GenerativeCard.tsx:1472: a send the chat accepted
// but did not report landed was taken as landed (its turn may have failed
// before it stored the answer). The card now waits for the chat's word.
describe("a send the chat accepted without reporting it landed", () => {
  it("stays held until the chat settles it, and says so if it never ran", async () => {
    const user = userEvent.setup();
    let unsent: (() => void) | undefined;
    const onSubmit = vi.fn<OnSubmit>(async (_m, onUnsentArg) => {
      unsent = onUnsentArg;
      return true;
    });
    render(<GenerativeCard cardId="pw" spec={portal} onSubmit={onSubmit} />);
    await user.type(screen.getByLabelText(/User/), "ann");
    await user.type(screen.getByLabelText(/Password/), "hunter2");
    await user.click(screen.getByRole("button", { name: "Connect" }));
    expect(await screen.findByTestId("genui-awaiting")).toBeTruthy();
    const hold = JSON.parse(window.localStorage.getItem("fleet.genui.pending.pw") ?? "null");
    expect(hold?.landed).toBeUndefined();
    await act(async () => unsent?.());
    expect(screen.getByText("Not sent. Try again.")).toBeTruthy();
  });
});

// agy on 08e92e55, P2 GenerativeCard.tsx:593: a landed hold typed against
// an answer the card has moved past stayed stored, and held the card again
// if the transcript came back to that answer (an earlier prompt edited).
describe("a landed hold the card's answer has moved past", () => {
  it("is removed instead of kept for later", () => {
    window.localStorage.setItem(
      "fleet.genui.pending.pw",
      JSON.stringify({ action: "go", at: Date.now(), after: "an-answer-before", send: "other-1", landed: true }),
    );
    render(<GenerativeCard cardId="pw" spec={portal} submission={answer(1)} onSubmit={() => {}} />);
    expect(screen.queryByTestId("genui-awaiting")).toBeNull();
    expect(window.localStorage.getItem("fleet.genui.pending.pw")).toBeNull();
  });
});

// Codex on 73fcd9f2: holds the previous frontend stored name a queue row by
// submission_id. The card tells the chat which kind of id a hold carries.
describe("a hold stored by the previous frontend", () => {
  it("is resumed as a submission id, and a new hold stores an input_id", async () => {
    window.localStorage.setItem(
      "fleet.genui.pending.pw",
      JSON.stringify({ action: "go", at: Date.now(), after: "", send: "earlier-1", watch: { conv: "conv1", sid: "sub-old", text: "x" } }),
    );
    const onResumeHeld = vi.fn<OnResumeHeld>();
    const view = render(<GenerativeCard cardId="pw" spec={portal} onSubmit={() => {}} onResumeHeld={onResumeHeld} />);
    expect(onResumeHeld).toHaveBeenCalledTimes(1);
    expect(onResumeHeld.mock.calls[0][1]).toBe("sub-old");
    expect(onResumeHeld.mock.calls[0][5]).toBe(true);
    view.unmount();
    resetPendingHolds();
    window.localStorage.clear();

    const { inputId } = await resendNewPassword();
    const hold = JSON.parse(window.localStorage.getItem("fleet.genui.pending.pw") ?? "null");
    expect(hold.watch).toEqual({ conv: "conv1", input: inputId });
    reloadWithHold();
    const resumed = vi.fn<OnResumeHeld>();
    render(<GenerativeCard cardId="pw" spec={portal} submission={answer(1)} onSubmit={() => {}} onResumeHeld={resumed} />);
    expect(resumed.mock.calls[0][1]).toBe(inputId);
    expect(resumed.mock.calls[0][5]).toBeFalsy();
  });
});

// agy on f28b2499, P1 GenerativeCard.tsx:667, and Codex (discussion_r5036847985):
// an id kept across a reload was reused for a password-only Edit and resend,
// because the stored form of both answers reads the same; the server then
// answered with the earlier send, and the new password was never sent.
describe("the input_id of a card answer", () => {
  async function editPassword(user: ReturnType<typeof userEvent.setup>, onSubmit: OnSubmit, password: string) {
    render(<GenerativeCard cardId="pw" spec={portal} submission={answer(1)} onSubmit={onSubmit} />);
    await user.click(screen.getByRole("button", { name: "Edit and resend" }));
    const box = screen.getByLabelText(/Password/);
    await user.clear(box);
    await user.type(box, password);
    await user.click(screen.getByRole("button", { name: "Connect" }));
  }

  it("is new for a password-only edit after a reload", async () => {
    const user = userEvent.setup();
    const { inputId } = await resendNewPassword();
    // That send settled while the page was away: no hold is left.
    cleanupRender();
    resetPendingHolds();
    window.localStorage.removeItem("fleet.genui.pending.pw");
    const onSubmit = vi.fn<OnSubmit>(async () => true);
    await editPassword(user, onSubmit, "hunter4");
    expect(onSubmit).toHaveBeenCalledTimes(1);
    expect(onSubmit.mock.calls[0][5]?.inputId).toBeTruthy();
    expect(onSubmit.mock.calls[0][5]?.inputId).not.toBe(inputId);
  });

  it("is new after the server said the send never ran, even for the same answer", async () => {
    const user = userEvent.setup();
    const { inputId, onUnsent, onSubmit } = await resendNewPassword();
    await act(async () => onUnsent());
    expect(screen.getByText("Not sent. Try again.")).toBeTruthy();
    const box = screen.getByLabelText(/Password/);
    await user.clear(box);
    await user.type(box, "hunter3");
    await user.click(screen.getByRole("button", { name: "Connect" }));
    expect(onSubmit).toHaveBeenCalledTimes(2);
    expect(onSubmit.mock.calls[1][5]?.inputId).toBeTruthy();
    expect(onSubmit.mock.calls[1][5]?.inputId).not.toBe(inputId);
  });

  // F-268 (agy on c9c2ee53, P1 GenerativeCard.tsx:670): Unlock stops the
  // server watch, so nothing would ever say the send settled and the id
  // stayed remembered. Once that send ran, the server answered the same
  // answer sent again with it (state "completed") and ran nothing: the new
  // send was dropped without a word. Unlock forgets the id.
  it("is new for the very same answer sent again after Unlock", async () => {
    const user = userEvent.setup();
    const { inputId, onSubmit } = await resendNewPassword();
    await user.click(screen.getByRole("button", { name: "Unlock" }));
    const box = screen.getByLabelText(/Password/);
    await user.clear(box);
    await user.type(box, "hunter3");
    await user.click(screen.getByRole("button", { name: "Connect" }));
    expect(onSubmit).toHaveBeenCalledTimes(2);
    expect(onSubmit.mock.calls[1][5]?.inputId).toBeTruthy();
    expect(onSubmit.mock.calls[1][5]?.inputId).not.toBe(inputId);
  });

});

// F-268 rework (agy on 523fda49): every other way a hold ends without its
// send settling kept the id too. The card keeps no id past its send.
describe("a card send's input_id after its hold ended unsettled", () => {
  const named = spec({
    title: "Name",
    components: [{ type: "text_input", id: "name", label: "Name" }],
    actions: [{ id: "go", label: "Save" }],
  });
  const nameAnswer = (name: string, messageId: number) => ({ cardId: "nm", actionId: "go", values: { name }, messageId });

  // Edits the answer to "bob" and sends it while a turn is running: the chat
  // queues it, and the card holds it.
  async function sendBob(user: ReturnType<typeof userEvent.setup>) {
    const onSubmit = vi.fn<OnSubmit>(async (_m, _u, onHeld, _s, _model, card) => {
      onHeld?.("conv1", card?.inputId ?? "");
      return true;
    });
    const view = render(<GenerativeCard cardId="nm" spec={named} submission={nameAnswer("ann", 1)} onSubmit={onSubmit} />);
    await user.click(screen.getByRole("button", { name: "Edit and resend" }));
    await user.clear(screen.getByLabelText(/Name/));
    await user.type(screen.getByLabelText(/Name/), "bob");
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect(await screen.findByTestId("genui-awaiting")).toBeTruthy();
    const [message, , , , , card] = onSubmit.mock.calls[0];
    return { view, onSubmit, message, inputId: card?.inputId ?? "" };
  }

  // F-268: a Retry (or Switch & retry) of the answer's failed turn first
  // deletes that turn on the server, then hands the answer back to the
  // card. Under the failed send's id, which the watch had not settled yet,
  // the server answered with the deleted turn and ran nothing: the turn was
  // gone with no replacement. A Retry always sends under a new id.
  it("is new for a Retry of the same answer while its send is still followed", async () => {
    const { onSubmit, message, inputId } = await sendBob(userEvent.setup());
    const detail: ResendDetail = { cardId: "nm", actionId: "go", message };
    await act(async () => {
      window.dispatchEvent(new CustomEvent(RESEND_EVENT, { detail }));
      await detail.done;
    });
    expect(detail.handled).toBe(true);
    expect(onSubmit).toHaveBeenCalledTimes(2);
    expect(onSubmit.mock.calls[1][0]).toBe(message);
    expect(onSubmit.mock.calls[1][5]?.inputId).toBeTruthy();
    expect(onSubmit.mock.calls[1][5]?.inputId).not.toBe(inputId);
  });

  // P2: a Retry sent while the card was scrolled off screen, taken over when
  // it mounts again; once that retry ran, Edit and resend of the same answer
  // must run too.
  it("is new for an Edit and resend after an off-screen Retry ran", async () => {
    const user = userEvent.setup();
    const { message, inputId } = await sendBob(user);
    cleanupRender();
    noteRetryHold("nm", { conv: "conv1", sid: "retry-1", actionId: "go", message });
    let landed: (() => void) | undefined;
    const onResumeHeld = vi.fn<OnResumeHeld>((...args) => {
      landed = args[4];
    });
    const onSubmit = vi.fn<OnSubmit>(async () => true);
    const view = render(<GenerativeCard cardId="nm" spec={named} submission={nameAnswer("ann", 1)} onSubmit={onSubmit} onResumeHeld={onResumeHeld} />);
    expect(screen.getByTestId("genui-awaiting")).toBeTruthy();
    await act(async () => landed?.());
    view.rerender(<GenerativeCard cardId="nm" spec={named} submission={nameAnswer("bob", 2)} onSubmit={onSubmit} onResumeHeld={onResumeHeld} />);
    expect(screen.queryByTestId("genui-awaiting")).toBeNull();
    await user.click(screen.getByRole("button", { name: "Edit and resend" }));
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect(onSubmit).toHaveBeenCalledTimes(1);
    expect(onSubmit.mock.calls[0][0]).toBe(message);
    expect(onSubmit.mock.calls[0][5]?.inputId).toBeTruthy();
    expect(onSubmit.mock.calls[0][5]?.inputId).not.toBe(inputId);
  });

  // P1: a queued answer drains into the transcript before the watch says it
  // ran; the card unlocks, and the same answer sent again must run.
  it("is new for the same answer resent once the transcript shows it", async () => {
    const user = userEvent.setup();
    const { view, onSubmit, message, inputId } = await sendBob(user);
    view.rerender(<GenerativeCard cardId="nm" spec={named} submission={nameAnswer("bob", 2)} onSubmit={onSubmit} />);
    expect(screen.queryByTestId("genui-awaiting")).toBeNull();
    await user.click(screen.getByRole("button", { name: "Edit and resend" }));
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect(onSubmit).toHaveBeenCalledTimes(2);
    expect(onSubmit.mock.calls[1][0]).toBe(message);
    expect(onSubmit.mock.calls[1][5]?.inputId).toBeTruthy();
    expect(onSubmit.mock.calls[1][5]?.inputId).not.toBe(inputId);
  });

  // P2: another tab pressed Unlock (its storage event clears the hold here).
  it("is new for the same answer resent after another tab unlocked it", async () => {
    const user = userEvent.setup();
    const { inputId, onSubmit } = await resendNewPassword();
    window.localStorage.removeItem("fleet.genui.pending.pw");
    act(() => {
      window.dispatchEvent(new StorageEvent("storage", { key: "fleet.genui.pending.pw" }));
    });
    expect(screen.queryByTestId("genui-awaiting")).toBeNull();
    const box = screen.getByLabelText(/Password/);
    await user.clear(box);
    await user.type(box, "hunter3");
    await user.click(screen.getByRole("button", { name: "Connect" }));
    expect(onSubmit).toHaveBeenCalledTimes(2);
    expect(onSubmit.mock.calls[1][5]?.inputId).toBeTruthy();
    expect(onSubmit.mock.calls[1][5]?.inputId).not.toBe(inputId);
  });

});

// agy on f28b2499, P2 GenerativeCard.tsx:566: a hold stored by the previous
// frontend names no answer, so once it landed nothing ever matched it, and
// the card stayed held for up to a week.
describe("a landed hold the previous frontend stored", () => {
  it("ends once the card shows an answer", async () => {
    await resendNewPassword();
    const hold = JSON.parse(window.localStorage.getItem("fleet.genui.pending.pw") ?? "null") as Record<string, unknown>;
    delete hold.heldAs;
    window.localStorage.setItem(
      "fleet.genui.pending.pw",
      JSON.stringify({ ...hold, send: "earlier-1", watch: { conv: "conv1", sid: "sub-old" } }),
    );
    cleanupRender();
    resetPendingHolds();
    let landed: (() => void) | undefined;
    const onResumeHeld = vi.fn<OnResumeHeld>((...args) => {
      landed = args[4];
    });
    render(<GenerativeCard cardId="pw" spec={portal} submission={answer(1)} onSubmit={() => {}} onResumeHeld={onResumeHeld} />);
    expect(screen.getByTestId("genui-awaiting")).toBeTruthy();
    expect(onResumeHeld.mock.calls[0][5]).toBe(true);
    await act(async () => landed?.());
    expect(screen.queryByTestId("genui-awaiting")).toBeNull();
    expect(window.localStorage.getItem("fleet.genui.pending.pw")).toBeNull();
  });
});

// F-268 (agy on c9c2ee53, P2 GenerativeCard.tsx:570): a hold the previous
// frontend stored (no heldAs) on a card with no answer on screen yet. The
// chat reports its send landed before the transcript shows the answer: the
// card must stay held, not open as a blank form over an answer that ran.
describe("a landed hold the previous frontend stored on an unanswered card", () => {
  it("holds until the card shows an answer", async () => {
    const user = userEvent.setup();
    const onSubmit = vi.fn<OnSubmit>(async (_m, _u, onHeld, _s, _model, card) => {
      onHeld?.("conv1", card?.inputId ?? "");
      return true;
    });
    render(<GenerativeCard cardId="pw" spec={portal} onSubmit={onSubmit} />);
    await user.type(screen.getByLabelText(/User/), "ann");
    await user.type(screen.getByLabelText(/Password/), "hunter2");
    await user.click(screen.getByRole("button", { name: "Connect" }));
    expect(await screen.findByTestId("genui-awaiting")).toBeTruthy();
    const hold = JSON.parse(window.localStorage.getItem("fleet.genui.pending.pw") ?? "null") as Record<string, unknown>;
    delete hold.heldAs;
    window.localStorage.setItem(
      "fleet.genui.pending.pw",
      JSON.stringify({ ...hold, send: "earlier-1", watch: { conv: "conv1", sid: "sub-old" } }),
    );
    cleanupRender();
    resetPendingHolds();
    let landed: (() => void) | undefined;
    const onResumeHeld = vi.fn<OnResumeHeld>((...args) => {
      landed = args[4];
    });
    const view = render(<GenerativeCard cardId="pw" spec={portal} onSubmit={() => {}} onResumeHeld={onResumeHeld} />);
    expect(screen.getByTestId("genui-awaiting")).toBeTruthy();
    await act(async () => landed?.());
    // No answer on screen yet: still held, the form not open to a duplicate.
    expect(screen.getByTestId("genui-awaiting")).toBeTruthy();
    expect(window.localStorage.getItem("fleet.genui.pending.pw")).not.toBeNull();
    // The transcript shows the answer: the hold is spent.
    view.rerender(<GenerativeCard cardId="pw" spec={portal} submission={answer(1)} onSubmit={() => {}} onResumeHeld={onResumeHeld} />);
    expect(screen.queryByTestId("genui-awaiting")).toBeNull();
    expect(window.localStorage.getItem("fleet.genui.pending.pw")).toBeNull();
  });
});
