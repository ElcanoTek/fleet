import { useSyncExternalStore } from "react";

// useNarrowScreen reports whether the window is phone-width (the same 640px
// line Tailwind's `sm:` draws). For the few places where a phone needs a
// different STRUCTURE, not just different CSS — the reply footer renders its
// occasional actions inline on a desktop and inside a bottom menu on a phone.
// Where matchMedia is missing (tests, old engines) it answers "not narrow".
const NARROW = mediaStore("(max-width: 640px)");
// Below Tailwind's `lg:`: dashboard view shows the board or the chat, not both.
const ONE_PANE = mediaStore("(max-width: 1023.98px)");

function mediaStore(query: string) {
  const mq = () =>
    typeof window !== "undefined" && typeof window.matchMedia === "function" ? window.matchMedia(query) : null;
  return {
    subscribe(onChange: () => void): () => void {
      const m = mq();
      m?.addEventListener("change", onChange);
      return () => m?.removeEventListener("change", onChange);
    },
    snapshot: () => mq()?.matches ?? false,
  };
}

export function useNarrowScreen(): boolean {
  return useSyncExternalStore(NARROW.subscribe, NARROW.snapshot, () => false);
}

export function useOnePaneScreen(): boolean {
  return useSyncExternalStore(ONE_PANE.subscribe, ONE_PANE.snapshot, () => false);
}
