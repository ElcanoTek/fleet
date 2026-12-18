// escapeLayers: one Escape closes one layer, the nearest (docs/WEB-UI-RULES.md,
// "Keyboard and focus").
//
// A layer that closes on Escape marks the key used (preventDefault), and a
// handler under it skips a used key. That holds while the layer on top hears
// the key first. One layer can sit under others and still hear it first: a
// Radix layer that stays open while the focus goes elsewhere (the Customize
// panel, a sheet beside the page). Radix layers listen on the document in the
// capture phase, before a menu, a house dialog, a rename field or anything
// else the focus is in, so the panel closed on an Escape meant for one of
// them: with it (a menu, Download chat…, a rename), or instead of it
// (Delete…: DialogShell skipped the key the panel had used).
//
// Such a layer does not decide on its own while the focus is outside it: it
// passes the key on to whatever has the focus, and closes only if nothing
// took it. Radix keeps a layer open only for a default-prevented Escape, so
// passing on means preventDefault, and that one event's preventDefault,
// stopPropagation and stopImmediatePropagation are wrapped to record a taker:
// whatever calls one of them from then on took the key. A window bubble-phase
// listener, which hears the key last, then closes the layer if the key is
// still nobody's (escapeLeftOver), and takes it. When two layers passed the
// same key on, one listener closes the newest of them, and the other stays for
// the next one: one Escape, one layer. A pass also prevents what the browser
// does with the key: in a search field with text (a patrols or log search
// beside the panel), it empties the field. So with the focus there, that
// listener empties the field instead, and the layer stays for the next one.
//
// An Escape the input method is composing with (cancelling a Japanese or
// Chinese candidate, say) is the input method's, not a layer's: nothing here
// acts on it (isComposing).
//
// A pass must come after the Radix layers above have heard the key: Radix
// closes a layer only for an Escape nobody has default-prevented, so a pass
// made before them would keep a menu over the passing layer open. A Radix
// layer passes from its own onEscapeKeyDown, which Radix calls only for the
// layer on top. Anything else passes from a capture-phase listener on <html>,
// which runs after every document capture listener (Radix's among them) and
// before the bubble phase (ChatReorderList).

import { useEffect, useLayoutEffect, useRef } from "react";

type Pass = { taken: boolean };
const passed = new WeakMap<Event, Pass>();

/** Whether the input method is composing with this key (keyCode 229). */
export function isComposing(event: KeyboardEvent): boolean {
  return event.isComposing || event.keyCode === 229;
}

const TAKERS = ["preventDefault", "stopPropagation", "stopImmediatePropagation"] as const;

/**
 * For the onEscapeKeyDown of a Radix layer that stays open while the focus
 * goes elsewhere (one that refuses to close on an outside interaction). With
 * the focus outside `surface`, keeps `surface` open for now and passes the key
 * on to whatever has the focus. Returns whether it kept the layer open, so the
 * layer is not to act on the key now. The layer closes from a window listener
 * when escapeLeftOver(event) says nothing took it. An Escape the input method
 * is composing with keeps the layer open and is passed to nobody.
 */
export function passEscapeOn(event: KeyboardEvent, surface: Element | null): boolean {
  if (isComposing(event)) {
    event.preventDefault();
    return true;
  }
  const active = document.activeElement;
  if (surface && active instanceof Element && surface.contains(active)) return false;
  // Passed on already by a layer that heard it first: the same pass.
  if (passed.has(event)) return true;
  // A key something has used already (a Radix layer above that closed on it)
  // is taken from the start.
  const pass: Pass = { taken: event.defaultPrevented };
  event.preventDefault();
  passed.set(event, pass);
  for (const name of TAKERS) {
    const own = event[name].bind(event);
    Object.defineProperty(event, name, {
      configurable: true,
      value: () => {
        pass.taken = true;
        own();
      },
    });
  }
  return true;
}

/**
 * Whether a key was passed on (passEscapeOn) and nothing took it: the layer
 * that passed it closes. Ask from a window bubble-phase listener, which hears
 * the key after everything else; one stopped on the way never gets there.
 */
export function escapeLeftOver(event: KeyboardEvent): boolean {
  const pass = passed.get(event);
  return pass !== undefined && !pass.taken;
}

/**
 * Whether something nearer the focus has used this key already. For a layer
 * that holds the focus and must leave a key an inner control has used: a key
 * passed on by a layer under it is used only once something takes it after
 * the pass. A handler under every layer reads event.defaultPrevented, which
 * a passed-on key always has: it is either taken, or the passing layer's.
 */
export function escapeUsed(event: KeyboardEvent): boolean {
  const pass = passed.get(event);
  return pass ? pass.taken : event.defaultPrevented;
}

// The open layers that close on a left-over Escape, oldest first, and the one
// window listener that closes the newest of them.
const closers: { close: () => void }[] = [];

function closeNewestOnLeftOver(e: KeyboardEvent): void {
  if (e.key !== "Escape" || isComposing(e) || !escapeLeftOver(e)) return;
  const newest = closers[closers.length - 1];
  if (!newest) return;
  e.preventDefault();
  if (emptySearchField()) return;
  newest.close();
}

// The browser's own Escape in a search field with text, which the pass
// prevented: the value emptied, then an input event, which React reads as a
// change. Whether there was one to empty.
function emptySearchField(): boolean {
  const field = document.activeElement;
  if (!(field instanceof HTMLInputElement) || field.type !== "search") return false;
  if (field.value === "" || field.readOnly || field.disabled) return false;
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")?.set?.call(field, "");
  field.dispatchEvent(new Event("input", { bubbles: true }));
  return true;
}

/**
 * While `open`, closes the layer that passed an Escape on when nothing took
 * it: from a window bubble-phase listener, after every other handler. Of the
 * layers open, the newest closes, and takes the key; the others stay.
 */
export function useCloseOnLeftOverEscape(open: boolean, close: () => void): void {
  const closeRef = useRef(close);
  useLayoutEffect(() => {
    closeRef.current = close;
  });
  useEffect(() => {
    if (!open) return;
    const entry = { close: () => closeRef.current() };
    closers.push(entry);
    if (closers.length === 1) window.addEventListener("keydown", closeNewestOnLeftOver);
    return () => {
      closers.splice(closers.indexOf(entry), 1);
      if (closers.length === 0) window.removeEventListener("keydown", closeNewestOnLeftOver);
    };
  }, [open]);
}
