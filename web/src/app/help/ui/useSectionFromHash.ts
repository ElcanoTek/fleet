// useSectionFromHash — a /help URL that names a section (#4-run-states) opens
// the guide at that section.
//
// The browser's own jump to a #fragment happens while the page loads, and a
// guide is rendered after that (its code and text arrive with the page's
// lazy chunk), so on a fresh load or a new tab the jump found nothing and the
// guide opened at its top. A soft navigation (navigate(), pushState) never
// jumps at all. So the help pages do it themselves, once the guide is on
// screen:
//
// - Once per navigation, never per render: the effect is keyed on the page
//   and the router's navigation count, so a re-render leaves the person's own
//   scrolling alone, and a contents link, a cross-reference or back/forward
//   (each a navigation) lands on its section.
// - The heading lands under the top bar: the scroller is <main>, below the
//   bar, and the headings' scroll-margin-top (globals.css, .guide-prose)
//   keeps a little room above them.
// - The heading takes the focus (tabIndex -1, without scrolling again), as
//   the Launchpad's step headings do, so a screen reader reads from there and
//   Tab carries on from it. Not out of a dialog or a field being typed in.
// - Arriving on a page (a fresh load, another guide) jumps; moving within the
//   page glides, unless the person asks for reduced motion.
// - A #fragment no heading has does nothing. (A new page starts at its top
//   either way: the shell does that, usePageStartsAtTop, in a layout effect
//   that runs before this passive one.)
// - The page's fonts can arrive after the jump and re-wrap the text above the
//   section; it is aligned once more then, unless the person has started to
//   scroll or type.
//
// The shell renders <SectionFromHash>, a leaf that draws nothing, rather than
// calling the hook itself: the navigation count changes on every #fragment
// link, and only this leaf needs to re-render for it, not the sidebar and the
// top bar.

import { useEffect, useRef, type RefObject } from "react";
import { useNavigationCount, usePathname } from "@/app/lib/navigation";

/** The h2/h3 under `root` whose id the #fragment names, if there is one. */
export function sectionFor(root: ParentNode, hash: string): HTMLElement | null {
  if (hash.length < 2) return null;
  let id: string;
  try {
    id = decodeURIComponent(hash.slice(1));
  } catch {
    return null;
  }
  // Compared, never put into a selector: the fragment is whatever the URL says.
  for (const heading of root.querySelectorAll<HTMLElement>("h2[id], h3[id]")) {
    if (heading.id === id) return heading;
  }
  return null;
}

function prefersReducedMotion(): boolean {
  try {
    return window.matchMedia?.("(prefers-reduced-motion: reduce)").matches ?? false;
  } catch {
    return false;
  }
}

// A navigation's focus never pulls the caret out of a field or the focus out
// of a dialog the person is in.
function mayTakeFocus(): boolean {
  const active = document.activeElement;
  if (!(active instanceof HTMLElement) || active === document.body) return true;
  if (active.closest('[role="dialog"], [role="alertdialog"]')) return false;
  return !(
    active instanceof HTMLInputElement ||
    active instanceof HTMLTextAreaElement ||
    active instanceof HTMLSelectElement ||
    active.isContentEditable
  );
}

const INTENT_EVENTS = ["wheel", "touchstart", "keydown", "pointerdown"] as const;

/**
 * Bring the section the URL's #fragment names into view inside `scrollerRef`
 * and focus its heading, on every navigation to `page` (see above).
 */
export function useSectionFromHash(scrollerRef: RefObject<HTMLElement | null>, page: string): void {
  const navigation = useNavigationCount();
  const shown = useRef<{ page: string; navigation: number } | null>(null);

  useEffect(() => {
    const scroller = scrollerRef.current;
    if (!scroller) return;
    const before = shown.current;
    shown.current = { page, navigation };
    // A new page, or this effect run again for the same navigation (React's
    // development double run): both are an arrival.
    const arrived = !before || before.page !== page || before.navigation === navigation;
    const target = sectionFor(scroller, window.location.hash);
    if (!target) return;
    const glide = !arrived && !prefersReducedMotion();
    target.scrollIntoView?.({ block: "start", behavior: glide ? "smooth" : "instant" });
    if (mayTakeFocus()) target.focus({ preventScroll: true });

    // The jump laid the page out, which is what starts its font loads; if
    // any are under way, align again when they are done. (A document without
    // a FontFaceSet, as in jsdom, has nothing to wait for.)
    const fonts: FontFaceSet | undefined = document.fonts;
    if (!fonts || fonts.status === "loaded") return;
    let settled = false;
    const stop = () => {
      settled = true;
      for (const type of INTENT_EVENTS) window.removeEventListener(type, stop, true);
    };
    for (const type of INTENT_EVENTS) window.addEventListener(type, stop, { capture: true, passive: true });
    void fonts.ready.then(() => {
      if (settled) return;
      stop();
      if (target.isConnected) target.scrollIntoView?.({ block: "start", behavior: "instant" });
    });
    return stop;
  }, [scrollerRef, page, navigation]);
}

/** SectionFromHash — useSectionFromHash for the current page, as a leaf that renders nothing. */
export function SectionFromHash({ scrollerRef }: { scrollerRef: RefObject<HTMLElement | null> }): null {
  useSectionFromHash(scrollerRef, usePathname());
  return null;
}
