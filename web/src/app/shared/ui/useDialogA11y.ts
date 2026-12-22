import { useEffect, useLayoutEffect, useRef, useState } from "react";
import type { RefObject } from "react";
import { isTopDialogLayer, pushDialogLayer } from "./dialogStack";
import { installFocusRescue } from "./focusRescue";
import { escapeUsed } from "./escapeLayers";

// useDialogA11y — shared modal accessibility behavior for the Operations Center
// modals (New Task, Settings). When `open` flips true it remembers the element
// that had focus (the trigger), moves focus into the dialog, traps Tab within
// it, closes on Escape, and restores focus to the trigger on close/unmount.
// It adds no animation of its own, so prefers-reduced-motion is honored by
// construction. Kept dependency-free (no focus-trap package) and small enough to
// share across the two modals this PR touches.
//
// onClose is read through a ref so the trap effect depends only on `open`: a
// parent re-render that hands us a fresh onClose closure must NOT tear down and
// re-arm the trap (that would yank focus back to the first field mid-typing).
//
// Note for callers with a close guard (dirty-form confirm): the hook always
// CALLS onClose on Escape — it never closes anything itself — so the guard
// lives in the onClose you pass (decide there whether to actually close).

const FOCUSABLE_SELECTOR =
  'a[href], button:not([disabled]), textarea:not([disabled]), input:not([disabled]), select:not([disabled]), [tabindex]:not([tabindex="-1"])';

// dialogStack is the module-wide order of currently-open dialogs using this
// hook, oldest first. Only the TOPMOST one reacts to Escape and Tab. Without
// it, a confirm summoned from inside another modal (Delete from the log
// viewer, Stop from the task modal) meant two document-level capture
// listeners: Escape in the confirm closed the confirm AND the modal under it
// (preventDefault does not stop propagation), and the two Tab traps fought
// over focus. Every open dialog still installs its listener — it just yields
// while something newer is open, and takes over again when that closes.
const isTopDialog = (token: symbol): boolean => isTopDialogLayer(token);

// Whether another dialog, still on screen, has the focus: usually one above
// this one (a confirm), but one below counts too. Either way the focus is
// already in a dialog, so a dialog closing now leaves it there.
function focusHeldAbove(container: HTMLElement | null): boolean {
  const active = typeof document !== "undefined" ? document.activeElement : null;
  return (
    active instanceof HTMLElement &&
    active.isConnected &&
    !(container?.contains(active) ?? false) &&
    active.closest('[role="dialog"], [role="alertdialog"]') !== null
  );
}

// Where a dialog drawn again under a layer above it (dialogStack.ts) sends
// the focus back when it closes: the element its earlier drawing would have.
// Kept until a microtask, like the stack's own hand-over.
const handedTriggers = new Map<unknown, HTMLElement | null>();

export type DialogA11yOptions = {
  // Where focus lands when the dialog opens. Defaults to the first focusable
  // element (historical behavior); the New Task modal points this at its
  // Prompt textarea so opening the form starts at the field that matters.
  initialFocusRef?: RefObject<HTMLElement | null>;
  // Optional explicit element to restore focus to when the dialog closes
  // (for example when the dialog was opened from an overflow menu item that
  // unmounted on activation).
  returnFocusRef?: RefObject<HTMLElement | null>;
  // The dialog's identity on the layer stack when more than one component
  // draws it: when one replaces the other while the dialog stays open, it
  // keeps its place, and a toast it raised stays on screen (dialogStack.ts).
  layerKey?: unknown;
};

export function useDialogA11y(
  open: boolean,
  containerRef: RefObject<HTMLElement | null>,
  onClose: () => void,
  options?: DialogA11yOptions,
): void {
  // Updated in a layout effect so an Escape right after a render reaches the
  // current onClose, not the previous render's (see DialogShell).
  const onCloseRef = useRef(onClose);
  useLayoutEffect(() => {
    onCloseRef.current = onClose;
  });
  // Same ref pattern as onClose: a fresh options object per render must not
  // re-arm the trap.
  const optionsRef = useRef(options);
  useEffect(() => {
    optionsRef.current = options;
  });
  // One token for the hook's life: development StrictMode's second run of
  // the effect below then reopens the same layer, which keeps its number.
  const [token] = useState(() => Symbol("dialog"));

  useEffect(() => {
    if (!open) return;
    const container = containerRef.current;
    const identity = optionsRef.current?.layerKey ?? token;
    // The trigger we restore focus to when the dialog closes.
    const trigger = handedTriggers.has(identity)
      ? (handedTriggers.get(identity) ?? null)
      : ((typeof document !== "undefined" ? document.activeElement : null) as HTMLElement | null);
    handedTriggers.delete(identity);
    const returnFocus = optionsRef.current?.returnFocusRef?.current ?? null;

    const focusables = (): HTMLElement[] =>
      container
        ? Array.from(container.querySelectorAll<HTMLElement>(FOCUSABLE_SELECTOR)).filter(
            (node) => node.offsetParent !== null || node === document.activeElement,
          )
        : [];

    const popLayer = pushDialogLayer(token, { key: optionsRef.current?.layerKey });

    // Move focus into the dialog: the caller's initial-focus target when set
    // and focusable, else the first focusable control, else the container.
    // Only when it is the top layer: a dialog drawn again under a confirm
    // (dialogStack.ts) took the focus out of the confirm, and Enter then
    // pressed a control of the dialog underneath.
    if (isTopDialog(token)) {
      const initial = optionsRef.current?.initialFocusRef?.current;
      const nodes = focusables();
      (initial ?? nodes[0] ?? container)?.focus();
    }
    // A control that takes the focus away with it (removed, or disabled
    // while busy) leaves the focus on the dialog (focusRescue.ts).
    const stopRescue = container ? installFocusRescue(container, () => isTopDialog(token)) : null;

    const onKeyDown = (event: KeyboardEvent) => {
      // A newer dialog is open on top of this one: its listener handles the
      // key; this one stays quiet so Escape closes one layer, not two.
      if (!isTopDialog(token)) return;
      if (event.key === "Escape") {
        // A layer above has used this Escape already. A dialog drawn again
        // under a confirm listens after the confirm does, and in a browser
        // the confirm has closed by the time this listener runs, so it
        // would close too: one Escape, two layers.
        if (escapeUsed(event)) return;
        // An expanded combobox inside the dialog owns this Escape: it closes
        // its own list (ModelPicker, the task form's recipient suggestions),
        // and the next Escape reaches the dialog. Listening in the capture
        // phase means the combobox cannot stop this itself.
        const target = event.target;
        if (
          target instanceof HTMLElement &&
          target.getAttribute("role") === "combobox" &&
          target.getAttribute("aria-expanded") === "true"
        ) {
          return;
        }
        event.preventDefault();
        onCloseRef.current();
        return;
      }
      if (event.key !== "Tab" || !container) return;
      const trapped = focusables();
      if (trapped.length === 0) {
        event.preventDefault();
        container.focus();
        return;
      }
      const first = trapped[0];
      const last = trapped[trapped.length - 1];
      const active = document.activeElement;
      const inside = container.contains(active);
      if (event.shiftKey && (active === first || active === container || !inside)) {
        event.preventDefault();
        last.focus();
      } else if (!event.shiftKey && (active === last || !inside)) {
        event.preventDefault();
        first.focus();
      }
    };

    document.addEventListener("keydown", onKeyDown, true);
    return () => {
      document.removeEventListener("keydown", onKeyDown, true);
      stopRescue?.();
      popLayer();
      const restoreTarget = returnFocus ?? trigger;
      // With the focus in a layer above (this dialog is being drawn again
      // under a confirm), the focus stays there, and the next drawing takes
      // the element to restore it to.
      if (focusHeldAbove(container)) {
        if (handedTriggers.size === 0) queueMicrotask(() => handedTriggers.clear());
        handedTriggers.set(identity, restoreTarget);
        return;
      }
      if (restoreTarget && typeof restoreTarget.focus === "function") {
        restoreTarget.focus();
      }
    };
  }, [open, containerRef, token]);
}

export default useDialogA11y;
