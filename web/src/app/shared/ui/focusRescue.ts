// installFocusRescue: when the control that has the focus inside a dialog
// goes away, the focus goes back to the dialog instead of the page behind it.
//
// A focused control that is removed, hidden, made inert or natively disabled
// (a Delete button while it deletes, a field while its form saves, a notice
// whose button did its job) takes the focus with it. Chromium then moves the
// focus to the page's <body>: the next Tab starts from the top of the page
// behind the dialog, and a screen reader loses its place. Chromium tells us
// with a `focusout` whose relatedTarget is null (nothing else took the
// focus); Firefox fires none when the control is removed, so removals inside
// the dialog are watched as well, as Radix's FocusScope does.
//
// Then, if the focus is still nowhere, the dialog element takes it: a screen
// reader reads the dialog's name again, and Tab goes on into the dialog. Not
// a control in it: the person may press Enter again, and the Cancel or Close
// beside a busy button would take that press.
//
// It waits a frame first, so a dialog that puts the focus somewhere better
// itself (the Patrol Launchpad's step heading, a field it opened) keeps that
// choice, and a dialog that is closing (its focus returns to the opener) is
// left alone. Only the top dialog acts, so a confirm over another dialog keeps
// the focus in the confirm.
//
// A dialog above that closes can leave the focus nowhere too: its opener, the
// control it gives the focus back to, went away while it was open (the task
// log viewer drawn again as the live view under a Delete confirm). This
// dialog, on top again, then takes the focus the same way, a frame later, so
// a closing dialog that does find its opener keeps that choice.
//
// The window losing the focus is not a loss: the control stays the page's
// active element. Nor is a move to another element, inside the dialog or not
// (a menu portalled to the page body).

import { subscribeDialogLayers } from "./dialogStack";

const DIALOG = '[role="dialog"], [role="alertdialog"]';

export function installFocusRescue(container: HTMLElement, isTop: () => boolean): () => void {
  const doc = container.ownerDocument;
  const view = doc.defaultView;
  // The dialog element: the container itself (DialogShell's panel) or the
  // dialog around it. It reads the dialog's name when it takes the focus.
  const dialog = container.closest<HTMLElement>(DIALOG) ?? container;
  // Made focusable for the rescue when it is not already, without a focus
  // ring: the dialog element is often the full-screen backdrop, and Chromium
  // would draw its ring round the whole screen (DialogShell's panel draws
  // none either). The focus is on the dialog itself, not on a control.
  const madeFocusable = !dialog.hasAttribute("tabindex");
  const outlineStyle = dialog.style.outlineStyle;
  if (madeFocusable) {
    dialog.setAttribute("tabindex", "-1");
    dialog.style.outlineStyle = "none";
  }

  const nowhere = () => {
    const active = doc.activeElement;
    return active === null || active === doc.body || active === doc.documentElement;
  };
  let cancel: (() => void) | null = null;
  const rescue = () => {
    cancel = null;
    if (!dialog.isConnected || !nowhere() || !isTop()) return;
    dialog.focus({ preventScroll: true });
  };
  const schedule = () => {
    if (cancel) return;
    if (view?.requestAnimationFrame) {
      const frame = view.requestAnimationFrame(rescue);
      cancel = () => view.cancelAnimationFrame(frame);
    } else {
      const timer = setTimeout(rescue, 16);
      cancel = () => clearTimeout(timer);
    }
  };
  const onFocusOut = (event: FocusEvent) => {
    if (event.relatedTarget === null) schedule();
  };
  const observer = new MutationObserver((records) => {
    if (nowhere() && records.some((r) => r.removedNodes.length > 0)) schedule();
  });
  // A layer above that closes and leaves the focus nowhere (its opener went
  // away with an earlier drawing of this dialog) leaves it to this dialog.
  const stopLayers = subscribeDialogLayers(() => {
    if (nowhere() && isTop()) schedule();
  });
  container.addEventListener("focusout", onFocusOut);
  observer.observe(container, { childList: true, subtree: true });
  return () => {
    stopLayers();
    container.removeEventListener("focusout", onFocusOut);
    observer.disconnect();
    cancel?.();
    cancel = null;
    if (madeFocusable) {
      dialog.removeAttribute("tabindex");
      dialog.style.outlineStyle = outlineStyle;
    }
  };
}
