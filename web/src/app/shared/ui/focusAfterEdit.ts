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
  // The edit can end by taking the editor's owner with it (a resent
  // message's row is replaced by the new turn's): no effect runs here again,
  // so the hand-off waits for that commit to be done instead.
  useLayoutEffect(
    () => () => {
      if (!armed.current) return;
      armed.current = false;
      const target = targetRef.current;
      queueMicrotask(() => {
        if (lost()) target()?.focus({ preventScroll: true });
      });
    },
    [],
  );
  return useCallback(() => {
    armed.current = true;
  }, []);
}

// The controls of a row that can take the focus, the ⋯ button first (where
// Rename was chosen). One not drawn (a collapsed rail hides the ⋯ button)
// refuses the focus: asking is the test, and the first that takes it wins.
function focusRowControl(row: Element): boolean {
  const controls = [
    ...row.querySelectorAll<HTMLElement>('[aria-haspopup="menu"]'),
    ...row.querySelectorAll<HTMLElement>("a[href], button:not([disabled])"),
  ];
  for (const el of controls) {
    el.focus({ preventScroll: true });
    if (document.activeElement === el) return true;
  }
  return false;
}

// The attributes a sidebar row is known by, whichever node draws it.
const ROW_IDS = ["data-conversation-id", "data-project-id"];

let stopFollowing: (() => void) | null = null;

// How long the focus follows a row: a rename is answered well within it.
const FOLLOW_MS = 5000;

// A rename the server accepts can move its row a moment later: it bumps a
// chat's last activity, so the activity sort moves it to Today, and a
// project's list is read again. React then draws the row anew in its new
// place, or moves its node there, and either way the focus on its ⋯ button
// falls to <body>. So the focus follows the row, found again by its id in the
// same section, each time the page is redrawn, until the person acts: a key,
// a press of the pointer, or the focus going anywhere else ends it. So does
// the row going, and FOLLOW_MS passing.
function followRow(at: Element): void {
  stopFollowing?.();
  const row = at.closest(ROW_IDS.map((a) => `[${a}]`).join(", "));
  const attr = row ? ROW_IDS.find((a) => row.hasAttribute(a)) : undefined;
  if (!row || !attr) return;
  const id = row.getAttribute(attr);
  const section = row.closest("section");
  const isRow = (el: Element) => el.closest(`[${attr}]`)?.getAttribute(attr) === id;
  const find = () => {
    const scope = section?.isConnected ? section : document.body;
    return [...scope.querySelectorAll(`[${attr}]`)].find((el) => el.getAttribute(attr) === id);
  };
  const observer = new MutationObserver(() => {
    if (!lost()) return;
    const now = find();
    if (!now || !focusRowControl(now)) stop();
  });
  const onFocusIn = (e: FocusEvent) => {
    if (!(e.target instanceof Element && isRow(e.target))) stop();
  };
  const stop = () => {
    observer.disconnect();
    window.clearTimeout(timer);
    document.removeEventListener("focusin", onFocusIn, true);
    document.removeEventListener("pointerdown", stop, true);
    document.removeEventListener("keydown", stop, true);
    if (stopFollowing === stop) stopFollowing = null;
  };
  const timer = window.setTimeout(stop, FOLLOW_MS);
  observer.observe(document.body, { childList: true, subtree: true });
  document.addEventListener("focusin", onFocusIn, true);
  document.addEventListener("pointerdown", stop, true);
  document.addEventListener("keydown", stop, true);
  stopFollowing = stop;
}

/**
 * For a rename field drawn in place of its row (the sidebar's): when it goes
 * while it has the focus (Enter saved, Escape cancelled), the focus goes to
 * the row's ⋯ button, where Rename was chosen, or to the row itself where the
 * button is not shown. The row is the field's parent element, which stays
 * while the field and the row's own controls take turns in it. A row the
 * saved name then moves keeps the focus where it lands (followRow).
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
        if (lost() && row.isConnected && focusRowControl(row)) followRow(row);
      });
    };
  }, [ref]);
}
