// escapeLayers: one Escape closes one layer, the nearest (docs/WEB-UI-RULES.md,
// "Keyboard and focus").
//
// A layer that closes on Escape marks the key used (preventDefault), and a
// handler under it skips a used key. That holds while the layer on top hears
// the key first. One layer can sit under another and still hear it first: a
// Radix layer that stays open while the focus goes elsewhere (the Customize
// panel, a sheet beside the page). Radix layers listen on the document in the
// capture phase, before a menu's or a house dialog's own listener, so the
// panel closed on an Escape meant for a menu or a dialog opened from the
// sidebar on top of it: with it (a menu, Download chat…), or instead of it
// (Delete…: DialogShell skipped the key the panel had used).
//
// Such a layer passes the key on: while the focus is in another layer outside
// it, it stays open (in Radix, by preventDefault in onEscapeKeyDown: the only
// way to keep it open) and marks the key passed on. The layer that holds the
// focus reads a passed-on key as still its own (escapeUsed), while every
// handler further down still sees a used key.

/** An element that is a layer of its own: a focus inside it is that layer's. */
export const LAYER_SELECTOR = '[role="dialog"], [role="alertdialog"], [role="menu"], [role="listbox"]';

// A control whose popup is open and keeps the focus on itself (the project
// visibility pill, the admin Users row menu): the popup is a layer, and the
// Escape is for it. A disclosure (aria-expanded, no popup) is not.
const OPEN_POPUP_TRIGGER = '[aria-expanded="true"][aria-haspopup]:not([aria-haspopup="false"])';

const passedOn = new WeakSet<Event>();

/**
 * For the onEscapeKeyDown of a Radix layer that stays open while the focus
 * goes elsewhere (modal={false}, or one that keeps itself open on an outside
 * interaction). With the focus in another layer outside `surface` (a menu,
 * popover or dialog opened on top of it), or on a control outside it whose
 * popup is open, keeps `surface` open and passes the key on to that layer.
 * Returns whether it did.
 */
export function passEscapeToFocusedLayer(event: KeyboardEvent, surface: Element | null): boolean {
  const active = document.activeElement;
  if (!surface || !(active instanceof Element) || surface.contains(active)) return false;
  if (!active.closest(LAYER_SELECTOR) && !active.matches(OPEN_POPUP_TRIGGER)) return false;
  event.preventDefault();
  passedOn.add(event);
  return true;
}

/**
 * Whether something nearer the focus has used this key already. For a layer
 * that holds the focus and must leave a key an inner control has used: a key
 * passed on by a layer under it (passEscapeToFocusedLayer) is not used, it is
 * this layer's. A handler under every layer reads event.defaultPrevented.
 */
export function escapeUsed(event: KeyboardEvent): boolean {
  return event.defaultPrevented && !passedOn.has(event);
}
