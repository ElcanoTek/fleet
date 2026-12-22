import { afterEach, describe, expect, it } from "vitest";
import {
  dialogLayersOpened,
  isTopDialogLayer,
  pushCoverLayer,
  pushDialogLayer,
  topDialogLayer,
} from "./dialogStack";

// The stack is module state: every test closes what it opens, and waits a
// microtask so a layer it closed cannot hand its number to the next test's.
const opened: (() => void)[] = [];
function open(push: () => () => void) {
  const close = push();
  opened.push(close);
  return close;
}
afterEach(async () => {
  for (const close of opened.splice(0).reverse()) close();
  await Promise.resolve();
});

describe("dialogStack", () => {
  it("numbers layers in the order they open", () => {
    const before = dialogLayersOpened();
    const a = {};
    const b = {};
    open(() => pushDialogLayer(a));
    expect(topDialogLayer()).toBe(before + 1);
    open(() => pushDialogLayer(b));
    expect(topDialogLayer()).toBe(before + 2);
    expect(isTopDialogLayer(b)).toBe(true);
    expect(isTopDialogLayer(a)).toBe(false);
  });

  // FU-85 review: a cover layer (the floating sidebar) opened over a dialog
  // counts for toasts, which wait behind it, but not for the dialogs'
  // keyboard handling, which it runs by its own means.
  it("leaves the dialog on top for the keyboard under a cover layer, and counts the cover for toasts", () => {
    const dialog = {};
    const cover = {};
    open(() => pushDialogLayer(dialog));
    const dialogNumber = topDialogLayer();
    open(() => pushCoverLayer(cover));
    expect(isTopDialogLayer(dialog)).toBe(true);
    expect(isTopDialogLayer(cover)).toBe(false);
    expect(topDialogLayer()).toBe(dialogNumber + 1);
    expect(topDialogLayer()).toBe(dialogLayersOpened());
  });

  it("is empty with nothing open", () => {
    const close = pushCoverLayer({});
    close();
    expect(topDialogLayer()).toBe(0);
    expect(isTopDialogLayer(undefined)).toBe(false);
  });

  // FU-85 review: a dialog drawn again while it stays open (the task log
  // viewer's live view replaced by the finished record) got a new number, and
  // its own toast waited behind it.
  it("gives a dialog drawn again in the same commit its number back, under a layer opened after it", async () => {
    const key = Symbol("log viewer");
    const live = {};
    const finished = {};
    const confirm = {};
    const closeLive = pushDialogLayer(live, { key });
    const liveNumber = topDialogLayer();
    open(() => pushDialogLayer(confirm));
    const confirmNumber = topDialogLayer();

    closeLive();
    open(() => pushDialogLayer(finished, { key }));
    expect(dialogLayersOpened()).toBe(confirmNumber);
    // The confirm opened after it stays on top, for the keyboard and toasts.
    expect(topDialogLayer()).toBe(confirmNumber);
    expect(isTopDialogLayer(confirm)).toBe(true);
    expect(isTopDialogLayer(finished)).toBe(false);
    opened.splice(0, 1)[0]();
    expect(topDialogLayer()).toBe(liveNumber);
    expect(isTopDialogLayer(finished)).toBe(true);
  });

  it("gives the same token its number back (StrictMode runs an effect twice)", () => {
    const token = {};
    const first = pushDialogLayer(token);
    const number = topDialogLayer();
    first();
    open(() => pushDialogLayer(token));
    expect(topDialogLayer()).toBe(number);
    expect(dialogLayersOpened()).toBe(number);
  });

  it("numbers a dialog opened again later as a new one", async () => {
    const token = {};
    const first = pushDialogLayer(token);
    const number = topDialogLayer();
    first();
    await Promise.resolve();
    open(() => pushDialogLayer(token));
    expect(topDialogLayer()).toBe(number + 1);
  });

  it("does not hand a dialog's number to a cover layer or another dialog", () => {
    const dialog = {};
    const first = pushDialogLayer(dialog);
    const number = topDialogLayer();
    first();
    open(() => pushCoverLayer(dialog));
    expect(topDialogLayer()).toBe(number + 1);
    open(() => pushDialogLayer({}));
    expect(topDialogLayer()).toBe(number + 2);
  });
});
