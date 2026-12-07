import type { KeyboardEvent } from "react";

// The keys of a radio group (WAI-ARIA APG "Radio Group"), for a group of
// role="radio" buttons inside a role="radiogroup". A native
// <input type="radio"> group gets all of this from the browser; a group of
// buttons gets none of it, and without it every option was its own Tab stop
// and the arrow keys did nothing.
//
// - The group is one Tab stop: the checked radio, or the first one when none
//   is checked (radioTabIndex). Every other radio has tabIndex -1.
// - ArrowRight/ArrowDown move to the next radio and ArrowLeft/ArrowUp to the
//   previous one, wrapping at either end; Home and End move to the first and
//   last. The radio moved to is checked.
// - Checking is a click on that radio, so a key takes exactly the path a
//   pointer does: the option's own onClick, with whatever it does besides
//   setting the value (seeding a field, asking for a confirmation).
// - A disabled radio (native or aria-disabled) is skipped.
// - A group whose choice takes effect at once (saved to the server, or one
//   that asks for a confirmation) marks itself data-activation="manual"
//   (RADIO_MANUAL): there the arrows only move the focus, so a person can
//   hear the options without picking each one on the way, and Space or Enter
//   (the button's own click) checks the focused radio. The same idea as the
//   APG's tabs with manual activation.
//
// Every role="radio" in the app goes through here (radioGroups.test.ts).

const NEXT = new Set(["ArrowRight", "ArrowDown"]);
const PREVIOUS = new Set(["ArrowLeft", "ArrowUp"]);

/** Spread on a role="radiogroup" whose choice takes effect at once. */
export const RADIO_MANUAL = { "data-activation": "manual" } as const;

function usable(radio: HTMLElement): boolean {
  return !radio.matches(":disabled") && radio.getAttribute("aria-disabled") !== "true";
}

/** The onKeyDown of every radio in a group of role="radio" buttons. */
export function onRadioGroupKeyDown(event: KeyboardEvent<HTMLElement>): void {
  const { key } = event;
  if (event.altKey || event.ctrlKey || event.metaKey) return;
  if (!NEXT.has(key) && !PREVIOUS.has(key) && key !== "Home" && key !== "End") return;
  const current = event.currentTarget;
  const group = current.closest('[role="radiogroup"]');
  if (!group) return;
  const radios = Array.from(group.querySelectorAll<HTMLElement>('[role="radio"]')).filter(
    (radio) => radio.closest('[role="radiogroup"]') === group && usable(radio),
  );
  const at = radios.indexOf(current);
  if (at < 0) return;
  // The key is the group's from here on: it must not also scroll the page.
  event.preventDefault();
  const last = radios.length - 1;
  const to =
    key === "Home" ? 0 : key === "End" ? last : NEXT.has(key) ? (at === last ? 0 : at + 1) : at === 0 ? last : at - 1;
  const target = radios[to];
  if (target === current) return;
  target.focus();
  if (group.getAttribute("data-activation") === "manual") return;
  // A click on a checked radio can mean "clear it" (an optional choice), so
  // only an unchecked one is clicked.
  if (target.getAttribute("aria-checked") !== "true") target.click();
}

/**
 * The tabIndex of the radio at `index` in a group whose checked radio is at
 * `checked` (-1: none is checked). `first` is the first radio a person can
 * pick, the Tab stop when none is checked.
 */
export function radioTabIndex(index: number, checked: number, first = 0): 0 | -1 {
  return index === (checked >= 0 ? checked : first) ? 0 : -1;
}
