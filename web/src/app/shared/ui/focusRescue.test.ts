import { afterEach, describe, expect, it } from "vitest";

import { isTopDialogLayer, pushDialogLayer } from "./dialogStack";
import { installFocusRescue } from "./focusRescue";

// The dialog focus rescue (focusRescue.ts). jsdom does not move the focus
// off a control that turns disabled, so these tests do what Chromium does
// then: blur it (a focusout with no relatedTarget, the focus on <body>). A
// removed control is what Firefox and jsdom do: the focus on <body>, no event.

const frame = () => new Promise<void>((resolve) => requestAnimationFrame(() => resolve()));
const frames = async (n = 2) => {
  for (let i = 0; i < n; i++) await frame();
};

let stops: Array<() => void> = [];
afterEach(() => {
  for (const stop of stops) stop();
  stops = [];
  document.body.innerHTML = "";
});

function dialog(html = "") {
  document.body.innerHTML = `
    <button id="opener">Open</button>
    <div id="panel" role="dialog" aria-label="Delete chat?" tabindex="-1">
      <h2 id="title" tabindex="-1">Delete chat?</h2>
      <button id="cancel">Cancel</button>
      <button id="delete">Delete</button>
      ${html}
    </div>`;
  const get = (id: string) => document.getElementById(id) as HTMLElement;
  return { panel: get("panel"), cancel: get("cancel"), del: get("delete") as HTMLButtonElement, title: get("title"), get };
}

function install(container: HTMLElement, isTop = () => true) {
  const stop = installFocusRescue(container, isTop);
  stops.push(stop);
  return stop;
}

describe("installFocusRescue", () => {
  it("puts the focus on the dialog when the focused button is disabled (Chromium's blur)", async () => {
    const { panel, del } = dialog();
    install(panel);
    del.focus();
    del.disabled = true;
    del.blur();
    expect(document.activeElement).toBe(document.body);
    await frames();
    expect(document.activeElement).toBe(panel);
  });

  it("puts the focus on the dialog when the focused control is removed (no focusout, as in Firefox)", async () => {
    const { panel, del } = dialog();
    install(panel);
    del.focus();
    del.remove();
    expect(document.activeElement).toBe(document.body);
    await frames();
    expect(document.activeElement).toBe(panel);
  });

  it("never moves the focus onto another control (Cancel would take a second Enter)", async () => {
    const { panel, del, cancel } = dialog();
    install(panel);
    del.focus();
    del.remove();
    await frames();
    expect(document.activeElement).not.toBe(cancel);
    expect(document.activeElement).toBe(panel);
  });

  it("leaves a move to another element alone", async () => {
    const { panel, del, cancel } = dialog();
    install(panel);
    del.focus();
    cancel.focus();
    await frames();
    expect(document.activeElement).toBe(cancel);
  });

  it("keeps a dialog's own choice: a focus moved within the frame wins", async () => {
    const { panel, del, title } = dialog();
    install(panel);
    // The Patrol Launchpad's own observer puts the focus on the step heading
    // in a microtask after the removal.
    const own = new MutationObserver(() => title.focus());
    own.observe(panel, { childList: true, subtree: true });
    del.focus();
    del.remove();
    await frames();
    own.disconnect();
    expect(document.activeElement).toBe(title);
  });

  it("only the top dialog acts", async () => {
    const { panel, del } = dialog();
    install(panel, () => false);
    del.focus();
    del.remove();
    await frames();
    expect(document.activeElement).toBe(document.body);
  });

  it("takes the focus when a dialog above closes and leaves it nowhere (its opener went away)", async () => {
    const { panel, get } = dialog('<button id="opener-inside">Delete</button>');
    const below = Symbol("below");
    const above = Symbol("above");
    const popBelow = pushDialogLayer(below);
    stops.push(popBelow);
    install(panel, () => isTopDialogLayer(below));
    const popAbove = pushDialogLayer(above);
    // The confirm above had the focus; its opener, inside this dialog, is gone.
    get("opener-inside").remove();
    (document.activeElement as HTMLElement | null)?.blur();
    await frames();
    expect(document.activeElement, "a dialog below does not take the focus from the one on top").toBe(document.body);
    popAbove();
    await frames();
    expect(document.activeElement).toBe(panel);
  });

  it("leaves the focus where a dialog above that closes puts it", async () => {
    const { panel, get } = dialog();
    const below = Symbol("below");
    const popBelow = pushDialogLayer(below);
    stops.push(popBelow);
    install(panel, () => isTopDialogLayer(below));
    const popAbove = pushDialogLayer(Symbol("above"));
    (document.activeElement as HTMLElement | null)?.blur();
    popAbove();
    get("cancel").focus();
    await frames();
    expect(document.activeElement).toBe(get("cancel"));
  });

  it("does nothing once uninstalled (a closing dialog returns the focus itself)", async () => {
    const { panel, del } = dialog();
    const stop = install(panel);
    del.focus();
    del.disabled = true;
    del.blur();
    stop();
    await frames();
    expect(document.activeElement).toBe(document.body);
  });

  it("a window blur is not a loss: the control stays the active element", async () => {
    const { panel, del } = dialog();
    install(panel);
    del.focus();
    del.dispatchEvent(new FocusEvent("focusout", { bubbles: true, relatedTarget: null }));
    await frames();
    expect(document.activeElement).toBe(del);
  });

  it("a container inside the dialog element rescues to the dialog element, made focusable while installed", async () => {
    document.body.innerHTML = `
      <div id="overlay" role="dialog" aria-label="Download chat">
        <div id="inner"><button id="go">Download</button></div>
      </div>`;
    const overlay = document.getElementById("overlay") as HTMLElement;
    const inner = document.getElementById("inner") as HTMLElement;
    const go = document.getElementById("go") as HTMLButtonElement;
    const stop = install(inner);
    expect(overlay.getAttribute("tabindex")).toBe("-1");
    // No focus ring round the whole screen when it takes the focus.
    expect(overlay.style.outlineStyle).toBe("none");
    go.focus();
    go.disabled = true;
    go.blur();
    await frames();
    expect(document.activeElement).toBe(overlay);
    stop();
    expect(overlay.hasAttribute("tabindex")).toBe(false);
    expect(overlay.style.outlineStyle).toBe("");
  });

  it("leaves a dialog element that is focusable already as it is", () => {
    const { panel } = dialog();
    const stop = install(panel);
    expect(panel.style.outlineStyle).toBe("");
    stop();
    expect(panel.getAttribute("tabindex")).toBe("-1");
  });
});
