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
// still nobody's (escapeLeftOver), and takes it, so a second layer that passed
// the same key on stays for the next one: one Escape, one layer.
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

const TAKERS = ["preventDefault", "stopPropagation", "stopImmediatePropagation"] as const;

/**
 * For the onEscapeKeyDown of a Radix layer that stays open while the focus
 * goes elsewhere (one that refuses to close on an outside interaction). With
 * the focus outside `surface`, keeps `surface` open for now and passes the key
 * on to whatever has the focus. Returns whether it did. The layer closes from
 * a window listener when escapeLeftOver(event) says nothing took it.
 */
export function passEscapeOn(event: KeyboardEvent, surface: Element | null): boolean {
  const active = document.activeElement;
  if (surface && active instanceof Element && surface.contains(active)) return false;
  // Passed on already by a layer that heard it first: the same pass.
  const already = passed.get(event);
  if (already) return !already.taken;
  event.preventDefault();
  const pass: Pass = { taken: false };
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

/**
 * While `open`, closes the layer that passed an Escape on when nothing took
 * it: from a window bubble-phase listener, after every other handler. It
 * takes the key as it closes, so another layer that passed it stays.
 */
export function useCloseOnLeftOverEscape(open: boolean, close: () => void): void {
  const closeRef = useRef(close);
  useLayoutEffect(() => {
    closeRef.current = close;
  });
  useEffect(() => {
    if (!open) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Escape" || !escapeLeftOver(e)) return;
      e.preventDefault();
      closeRef.current();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [open]);
}
