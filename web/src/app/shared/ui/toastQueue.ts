import { useCallback, useEffect, useRef, useState, useSyncExternalStore, type ReactNode } from "react";
import { createPortal } from "react-dom";
import { dialogLayersOpened, subscribeDialogLayers, topDialogLayer } from "./dialogStack";

// useToastQueue — the toasts of one source (shared/ui/Toast.tsx, the chat's
// ChatToasts.tsx and its sidebar error notice), and which of them may be on
// screen.
//
// A toast waits behind a modal dialog opened after it. Toasts are on the
// toast layer, above every dialog, so a toast still up when a dialog opened
// was drawn over it: on a phone over the dialog's close button, and for as
// long as it stayed, which for the Connections page's failed sign-in is until
// it is dismissed. Its own close button was out of reach from the keyboard,
// because the dialog keeps Tab inside itself. So while a dialog opened after
// a toast is open, the toast is not drawn at all (nothing to cover, nothing
// in the tab order or the accessibility tree), and it comes back when that
// dialog closes. An error or a warning that disappears by itself comes back
// with the time it had left, so it keeps its full time on screen; a
// confirmation ("Saved", "Copied") keeps counting while it waits, and one
// whose time ran out does not come back long after the fact.
//
// The sidebar, where it floats over the page, also holds the keyboard, and a
// toast waits behind it the same way (pushCoverLayer in dialogStack.ts).
//
// A toast raised while a dialog is open is that dialog's own (a save that
// failed, a link copied): it shows over the dialog. It waits in turn behind a
// dialog opened over that one, such as a confirm. When it comes back, a
// screen reader announces it again, as it does any toast that appears.
//
// Development StrictMode runs each effect twice on mount. A dialog's layer
// then closes and opens again in the same commit and keeps its number
// (dialogStack.ts), so a toast raised in that commit is ordered against it
// as in a production build. What still differs in development: an effect
// that shows a toast on mount without a guard of its own shows it twice
// (Connections keeps the last message it showed in a ref for that).

export type QueuedToast<T> = T & { id: number };

type Entry<T> = { toast: QueuedToast<T>; raisedAt: number };

// The time a toast that disappears by itself has left. A held toast's runs
// only while the toast is shown.
type Clock = {
  remaining: number;
  startedAt: number;
  timer: ReturnType<typeof setTimeout> | null;
  hold: boolean;
};

export type ShowOptions = {
  // Replace every toast this provider has instead of adding one.
  replace?: boolean;
  // Stop the toast's time while it waits behind a dialog: for an error or a
  // warning, which the reader still needs when the dialog closes.
  holdWhileHidden?: boolean;
};

export function useToastQueue<T extends object>(): {
  shown: QueuedToast<T>[];
  show: (toast: T, durationMs: number, options?: ShowOptions) => void;
  dismiss: (id: number) => void;
} {
  const [entries, setEntries] = useState<Entry<T>[]>([]);
  const nextId = useRef(1);
  const clocks = useRef(new Map<number, Clock>());
  const top = useSyncExternalStore(subscribeDialogLayers, topDialogLayer, topDialogLayer);

  const dismiss = useCallback((id: number) => {
    setEntries((prev) => prev.filter((e) => e.toast.id !== id));
  }, []);

  const show = useCallback((toast: T, durationMs: number, options?: ShowOptions) => {
    const id = nextId.current++;
    const entry: Entry<T> = { toast: { ...toast, id }, raisedAt: dialogLayersOpened() };
    if (durationMs > 0) {
      clocks.current.set(id, {
        remaining: durationMs,
        startedAt: 0,
        timer: null,
        hold: options?.holdWhileHidden ?? false,
      });
    }
    setEntries((prev) => (options?.replace ? [entry] : [...prev, entry]));
  }, []);

  // Shown unless a dialog opened after it is open: the top layer is the one
  // opened last, so it is enough to compare with that.
  const shown = entries.filter((e) => top <= e.raisedAt).map((e) => e.toast);
  const shownKey = shown.map((t) => t.id).join(",");

  // Run the clocks of the toasts on screen, and of those not held. The
  // cleanup stops every clock with the time it has left, and the next run
  // starts them again, except a held toast's while it is hidden: that one
  // keeps its time for when the dialog closes.
  useEffect(() => {
    const live = new Set(entries.map((e) => e.toast.id));
    const onScreen = new Set(shownKey ? shownKey.split(",").map(Number) : []);
    const running = clocks.current;
    for (const [id, clock] of running) {
      if (!live.has(id)) {
        running.delete(id);
        continue;
      }
      if (clock.hold && !onScreen.has(id)) continue;
      running.set(id, {
        ...clock,
        startedAt: Date.now(),
        timer: setTimeout(() => dismiss(id), clock.remaining),
      });
    }
    return () => {
      const now = Date.now();
      for (const [id, clock] of running) {
        if (clock.timer === null) continue;
        clearTimeout(clock.timer);
        running.set(id, {
          ...clock,
          remaining: Math.max(0, clock.remaining - (now - clock.startedAt)),
          startedAt: 0,
          timer: null,
        });
      }
    };
  }, [entries, shownKey, dismiss]);

  return { shown, show, dismiss };
}

// ToastLayer — where every toast is drawn: the page body, so --layer-toast
// is a z-index among the page's own layers. Drawn inside the page, a toast
// took the stacking context of whatever held it: the settings section's
// entrance animation makes one, so on Settings a toast raised in a dialog
// portalled to the body (Connections' "Show all") was drawn under that
// dialog's scrim, and with reduced motion (no animation, no stacking
// context) over it.
export function ToastLayer({ children }: { children: ReactNode }) {
  return createPortal(children, document.body);
}
