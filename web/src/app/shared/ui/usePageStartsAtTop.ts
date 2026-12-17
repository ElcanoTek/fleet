// usePageStartsAtTop — a new page in a shell starts at the top.
//
// Settings and the Guides keep one shell mounted across their pages (the
// sidebar, the top bar, the sub-nav), and its <main> is the scroller. The
// router's scrollTo(0, 0) moves the window, which does not scroll here, so a
// page opened from the sub-nav came up at the offset the page before was read
// to (Memories halfway down, because General had been scrolled). A page load
// starts at the top; so does a page opened in the shell.
//
// Only a change of path is a new page. A tab, a picker or a search on the
// same page (?tab=…, kept until you leave the page, #2376) and a #fragment
// leave the scroll alone; a page that has sections brings the one its
// #fragment names into view itself (help/ui/useSectionFromHash.ts), and does
// it in a passive effect, after this one has run.
//
// A layout effect, so the new page is never painted at the old offset first.

import { useLayoutEffect, useRef, type RefObject } from "react";
import { usePathname } from "@/app/lib/navigation";

export function usePageStartsAtTop(scrollerRef: RefObject<HTMLElement | null>): void {
  const pathname = usePathname();
  const shown = useRef(pathname);
  useLayoutEffect(() => {
    if (shown.current === pathname) return;
    shown.current = pathname;
    const scroller = scrollerRef.current;
    if (scroller) scroller.scrollTop = 0;
  }, [scrollerRef, pathname]);
}
