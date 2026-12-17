import { useCallback, useEffect, useLayoutEffect, useRef, type RefObject } from "react";

// An inline editor (a rename field, a message being edited) that goes away
// when the edit ends takes the keyboard focus with it: the browser puts it on
// <body>, and the next Tab starts from the top of the page. Ending the edit by
// keyboard (Enter, Escape) or by a button inside the editor hands it back to
// the control the edit belongs to instead. An edit that ended because the
// focus went somewhere else (a click away) leaves it there.

const lost = () => {
  const at = document.activeElement;
  return at === null || at === document.body || at === document.documentElement;
};

/**
 * For an editor whose parent decides when it goes (`editing`). Call the
 * returned function from the editor's Enter, Escape and its own buttons, as
 * the edit ends: once the editor is gone, a focus left on nothing goes to
 * `target()` (the control the edit started from, or its row's).
 */
export function useFocusBackAfterEdit(
  editing: boolean,
  target: () => HTMLElement | null | undefined,
): () => void {
  const armed = useRef(false);
  const targetRef = useRef(target);
  useLayoutEffect(() => {
    targetRef.current = target;
  });
  useEffect(() => {
    if (editing || !armed.current) return;
    armed.current = false;
    if (lost()) targetRef.current()?.focus({ preventScroll: true });
  }, [editing]);
  return useCallback(() => {
    armed.current = true;
  }, []);
}

/**
 * For a rename field drawn in place of its row (the sidebar's): when it goes
 * while it has the focus (Enter saved, Escape cancelled), the focus goes to
 * the row's ⋯ button, where Rename was chosen, or to the row itself where the
 * button is not shown. The row is the field's parent element, which stays
 * while the field and the row's own controls take turns in it.
 */
export function useFocusBackToRow(ref: RefObject<HTMLElement | null>): void {
  useLayoutEffect(() => {
    const field = ref.current;
    const row = field?.parentElement ?? null;
    return () => {
      // Runs before the field leaves the page, so it still has the focus.
      if (!field || !row || document.activeElement !== field) return;
      // The row's own controls come back in the same commit, after this:
      // look once it is done.
      queueMicrotask(() => {
        if (!lost() || !row.isConnected) return;
        const controls = [
          ...row.querySelectorAll<HTMLElement>('[aria-haspopup="menu"]'),
          ...row.querySelectorAll<HTMLElement>("a[href], button:not([disabled])"),
        ];
        // One not drawn (a collapsed rail hides the ⋯ button) refuses the
        // focus: asking is the test, and the first that takes it wins.
        for (const el of controls) {
          el.focus({ preventScroll: true });
          if (document.activeElement === el) return;
        }
      });
    };
  }, [ref]);
}
