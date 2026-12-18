// Menu — the shared anchored popover surface for the unified rail (#169). The
// conversation-row kebab, the footer account menu, and the bulk-action pickers
// all render through this one primitive so they read as the same component
// family (same surface, same keyboard contract), per the design.
//
// Optional side flyout (#169 audit / handoff): a Menu may host ONE flyout (e.g.
// "Labels") that opens BESIDE the main menu — both visible at
// once — anchored to the triggering menu item and placed to the side, flipping
// to stay on-screen (the handoff's placeFlyout behavior). The caller owns which
// flyout is open (so opening one closes the other); the Menu owns positioning,
// focus, and dismissal.
//
// Accessibility contract:
//   - role="menu" with a focus trap while open; Tab/Shift+Tab cycle within the
//     focused surface; ArrowUp/Down (+ Home/End) move between its items.
//   - Escape on the flyout closes the flyout and returns focus to its trigger
//     item; Escape on the main menu closes the menu and returns focus to the
//     anchor that opened it.
//   - An outside pointer-down (outside BOTH menu and flyout), a scroll that
//     moves the anchor, or a resize closes the menu.
//   - Opening focuses the first item; opening the flyout focuses its first item.
//   - The open animation is suppressed under prefers-reduced-motion.
//
// Positioning is fixed and applied imperatively in a layout effect that runs on
// every render while open (the element renders visibility:hidden in JSX, so each
// parent re-render re-applies that hidden style; re-positioning each commit
// re-reveals it before paint — an open menu never blinks out on an unrelated
// state update). The surfaces are portaled to <body> so `fixed` is truly
// viewport-relative (the rail <aside>'s transform/backdrop-filter would
// otherwise be the containing block and fling them off-screen).

import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
  type ReactNode,
  type RefObject,
} from "react";
import { createPortal } from "react-dom";

export type MenuPlacement = "bottom-end" | "top-stretch" | "top-start" | "top-end" | "right-start";

const VIEWPORT_MARGIN = 8;

// Space left between the menu surface and a flyout opened beside it.
const FLYOUT_GAP = 6;

function focusableItems(container: HTMLElement): HTMLElement[] {
  // The surfaces only ever render visible controls, so a plain selector is
  // sufficient — and avoids an offsetParent visibility check that has no layout
  // to read in jsdom tests.
  return Array.from(
    container.querySelectorAll<HTMLElement>(
      'button:not([disabled]), input:not([disabled]), [href], [tabindex]:not([tabindex="-1"])',
    ),
  );
}

function isEditableControl(element: Element | null): boolean {
  return (
    element instanceof HTMLInputElement ||
    element instanceof HTMLTextAreaElement ||
    element instanceof HTMLSelectElement ||
    (element instanceof HTMLElement && element.isContentEditable)
  );
}

// handleMenuKeys provides the shared keyboard contract for a popover surface:
// Escape (delegated to onEscape), arrow/Home/End navigation, and a Tab focus
// trap, all scoped to the given container's focusable items.
function handleMenuKeys(
  e: React.KeyboardEvent<HTMLDivElement>,
  container: HTMLElement | null,
  onEscape: () => void,
) {
  if (!container) return;
  if (e.key === "Escape") {
    e.preventDefault();
    e.stopPropagation();
    onEscape();
    return;
  }
  const items = focusableItems(container);
  if (items.length === 0) return;
  const active = document.activeElement as HTMLElement | null;
  const index = active ? items.indexOf(active) : -1;
  if (e.key === "ArrowDown") {
    e.preventDefault();
    items[(index + 1 + items.length) % items.length]?.focus();
  } else if (e.key === "ArrowUp") {
    e.preventDefault();
    items[(index - 1 + items.length) % items.length]?.focus();
  } else if (e.key === "Home") {
    e.preventDefault();
    items[0]?.focus();
  } else if (e.key === "End") {
    e.preventDefault();
    items[items.length - 1]?.focus();
  } else if (e.key === "Tab") {
    e.preventDefault();
    const dir = e.shiftKey ? -1 : 1;
    items[(index + dir + items.length) % items.length]?.focus();
  }
}

function positionMenu(menu: HTMLElement, anchor: DOMRect, placement: MenuPlacement) {
  // The menu is portaled to <body>, so these are true viewport coordinates.
  // offsetWidth/offsetHeight are measurable while visibility:hidden (still laid out).
  const vw = window.innerWidth;
  const vh = window.innerHeight;
  // Never taller than the room it opens into: a menu above its anchor gets the
  // space above it, any other the viewport. Past that it scrolls (the surface
  // is overflow-y-auto), so a long menu on a short screen — a phone in
  // landscape, with 44px touch rows — keeps its last items reachable.
  const room = placement.startsWith("top-") ? anchor.top - 6 - VIEWPORT_MARGIN : vh - 2 * VIEWPORT_MARGIN;
  menu.style.maxHeight = `${Math.max(0, Math.floor(Math.min(room, vh - 2 * VIEWPORT_MARGIN)))}px`;
  const w = menu.offsetWidth;
  const h = menu.offsetHeight;
  const clamp = (v: number, max: number) => Math.min(Math.max(v, VIEWPORT_MARGIN), Math.max(VIEWPORT_MARGIN, max));

  menu.style.position = "fixed";
  if (placement === "top-stretch") {
    menu.style.right = "auto";
    menu.style.top = "auto";
    menu.style.left = `${Math.round(anchor.left)}px`;
    menu.style.width = `${Math.round(anchor.width)}px`;
    menu.style.bottom = `${Math.round(vh - anchor.top + 6)}px`;
  } else if (placement === "top-start") {
    // Collapsed-rail account menu (the design's `.rail.collapsed .account-menu`):
    // opens above a narrow anchor, nudged 0.3rem in from the anchor's left edge
    // instead of stretching to it. 15rem is the design's base width; the menu
    // may grow to its content (the Theme segmented control is wider than the
    // design's) so nothing clips, capped and clamped fully on-screen.
    menu.style.right = "auto";
    menu.style.top = "auto";
    menu.style.minWidth = "15rem";
    menu.style.maxWidth = "20rem";
    menu.style.width = "max-content";
    const mw = menu.offsetWidth; // re-measure with the sizing mode applied
    menu.style.left = `${Math.round(clamp(anchor.left + 5, vw - mw - VIEWPORT_MARGIN))}px`;
    menu.style.bottom = `${Math.round(vh - anchor.top + 6)}px`;
  } else if (placement === "right-start") {
    // Beside a narrow anchor (a collapsed rail's icon strip): to its right,
    // top edges aligned, flipping to the left if it would overflow, and
    // clamped vertically so an anchor near the top or bottom of the
    // viewport never pushes the menu off-screen.
    let left = anchor.right + 6;
    if (left + w > vw - VIEWPORT_MARGIN) left = anchor.left - 6 - w;
    menu.style.right = "auto";
    menu.style.bottom = "auto";
    menu.style.left = `${Math.round(clamp(left, vw - w - VIEWPORT_MARGIN))}px`;
    menu.style.top = `${Math.round(clamp(anchor.top, vh - h - VIEWPORT_MARGIN))}px`;
  } else if (placement === "top-end") {
    // Bulk-bar popovers: open ABOVE the bar,
    // right edges aligned to the anchor, clamped fully on-screen.
    const left = clamp(anchor.right - w, vw - w - VIEWPORT_MARGIN);
    menu.style.right = "auto";
    menu.style.top = "auto";
    menu.style.left = `${Math.round(left)}px`;
    menu.style.bottom = `${Math.round(vh - anchor.top + 6)}px`;
  } else {
    // bottom-end: right edges aligned to the anchor, but clamped fully on-screen
    // (a rail kebab sits near the left edge, so a right-aligned menu would
    // otherwise overflow off the left). Vertically: below the anchor, flipping
    // above it when there is no room below.
    const left = clamp(anchor.right - w, vw - w - VIEWPORT_MARGIN);
    let top = anchor.bottom + 4;
    if (top + h > vh - VIEWPORT_MARGIN) {
      const above = anchor.top - 4 - h;
      top = above >= VIEWPORT_MARGIN ? above : clamp(vh - h - VIEWPORT_MARGIN, vh - h - VIEWPORT_MARGIN);
    }
    menu.style.right = "auto";
    menu.style.bottom = "auto";
    menu.style.left = `${Math.round(left)}px`;
    menu.style.top = `${Math.round(top)}px`;
  }
  menu.style.visibility = "visible";
}

// positionFlyout places a flyout beside its trigger item (the handoff's
// placeFlyout): open to the right, flip to the left if it would overflow, and
// clamp vertically so it stays fully on-screen.
//
// The gap is measured from the MENU's edge, not the trigger item's. The item
// is inset by the surface's own padding (p-1.5 → 6px), which is exactly the
// gap we want to leave — so anchoring to the item put the flyout flush against
// the menu, and which side of flush it landed on came down to sub-pixel
// rounding of two independently rounded `left` values. Menus whose widest item
// changed by a few pixels could therefore start overlapping their own flyout.
function positionFlyout(flyout: HTMLElement, anchor: DOMRect, menu: DOMRect) {
  const vw = window.innerWidth;
  const vh = window.innerHeight;
  flyout.style.maxHeight = `${Math.max(0, vh - 2 * VIEWPORT_MARGIN)}px`;
  const w = flyout.offsetWidth;
  const h = flyout.offsetHeight;
  let left = Math.max(anchor.right, menu.right) + FLYOUT_GAP;
  if (left + w > vw - VIEWPORT_MARGIN) {
    left = Math.min(anchor.left, menu.left) - w - FLYOUT_GAP;
  }
  if (left < VIEWPORT_MARGIN) left = VIEWPORT_MARGIN;
  let top = anchor.top - FLYOUT_GAP;
  if (top + h > vh - VIEWPORT_MARGIN) top = vh - VIEWPORT_MARGIN - h;
  if (top < VIEWPORT_MARGIN) top = VIEWPORT_MARGIN;
  flyout.style.position = "fixed";
  flyout.style.left = `${Math.round(left)}px`;
  flyout.style.top = `${Math.round(top)}px`;
  flyout.style.visibility = "visible";
}

const SURFACE_CLASS =
  "grid min-w-[9rem] gap-0.5 overflow-y-auto overscroll-contain rounded-[var(--radius-md)] border border-[var(--color-border-strong)] bg-[var(--color-surface-2)] p-1.5 shadow-[var(--shadow-md)] outline-none motion-safe:animate-pop-up";

export function Menu({
  open,
  onClose,
  anchorRef,
  children,
  placement = "bottom-end",
  label,
  className,
  flyout,
  flyoutOpen = false,
  flyoutAnchorRef,
  onFlyoutClose,
  flyoutLabel,
}: {
  open: boolean;
  onClose: () => void;
  anchorRef: RefObject<HTMLElement | null>;
  children: ReactNode;
  placement?: MenuPlacement;
  label?: string;
  className?: string;
  // Optional side flyout (e.g. labels). When flyoutOpen, `flyout` renders
  // beside the menu, anchored to flyoutAnchorRef (the triggering item).
  flyout?: ReactNode;
  flyoutOpen?: boolean;
  flyoutAnchorRef?: RefObject<HTMLElement | null>;
  onFlyoutClose?: () => void;
  flyoutLabel?: string;
}) {
  const menuRef = useRef<HTMLDivElement | null>(null);
  const flyoutRef = useRef<HTMLDivElement | null>(null);
  const positionedAnchorRef = useRef<DOMRect | null>(null);
  const showFlyout = Boolean(flyout) && flyoutOpen;

  // Measure + reveal before paint. Runs after every render (see file header).
  useLayoutEffect(() => {
    if (!open) return;
    const anchor = anchorRef.current;
    const menu = menuRef.current;
    if (anchor && menu) {
      const rect = anchor.getBoundingClientRect();
      positionMenu(menu, rect, placement);
      positionedAnchorRef.current = rect;
    }
    const flyEl = flyoutRef.current;
    const flyAnchor = flyoutAnchorRef?.current;
    if (showFlyout && flyEl && flyAnchor && menu) {
      positionFlyout(
        flyEl,
        flyAnchor.getBoundingClientRect(),
        menu.getBoundingClientRect(),
      );
    }
  });

  // Re-place the menu when its own size changes after the layout effect ran: an
  // item that renders a moment later (one reading the account's permissions)
  // must not push the grown menu off the bottom of a short screen.
  useEffect(() => {
    if (!open || typeof ResizeObserver === "undefined") return;
    const menu = menuRef.current;
    if (!menu) return;
    const observer = new ResizeObserver(() => {
      const anchor = anchorRef.current;
      if (!anchor) return;
      const rect = anchor.getBoundingClientRect();
      positionMenu(menu, rect, placement);
      positionedAnchorRef.current = rect;
    });
    observer.observe(menu);
    return () => observer.disconnect();
  }, [open, anchorRef, placement]);

  // Closing with the focus inside, the menu hands it back to its button, as
  // its Escape does. An item that closes the menu (most do) leaves the page
  // with it, and the focus fell to <body>: a dialog or panel the item opened
  // then took <body> for its opener, and closing, handed the focus back to
  // nowhere, so the next Tab started at the top of the page. Now the button
  // has it when that layer opens (this runs in the commit, before the layer's
  // own effects), so the layer returns it there. An item that moves the focus
  // itself (a rename field, the composer) still does, a moment later.
  //
  // focusedItemRef: the item (of the menu or its flyout) that has the focus,
  // or null once the focus has moved anywhere else.
  const focusedItemRef = useRef<Element | null>(null);
  useEffect(() => {
    if (!open) return;
    const onFocusIn = (e: FocusEvent) => {
      const at = e.target instanceof Element ? e.target : null;
      const inside = at !== null && Boolean(menuRef.current?.contains(at) || flyoutRef.current?.contains(at));
      focusedItemRef.current = inside ? at : null;
    };
    document.addEventListener("focusin", onFocusIn);
    return () => document.removeEventListener("focusin", onFocusIn);
  }, [open]);
  useLayoutEffect(() => {
    if (!open) return;
    const anchor = anchorRef.current;
    return () => {
      const item = focusedItemRef.current;
      focusedItemRef.current = null;
      if (!item) return;
      // Gone with the menu (the menu closed: its surfaces left the page
      // first), or about to go (the menu itself is unmounting).
      const at = document.activeElement;
      if (at === null || at === document.body || at === item) anchor?.focus({ preventScroll: true });
    };
  }, [open, anchorRef]);

  // Focus the first item on open.
  useEffect(() => {
    if (!open) return;
    const menu = menuRef.current;
    if (menu) (focusableItems(menu)[0] ?? menu).focus();
  }, [open]);

  // Focus the flyout's first item when it opens.
  useEffect(() => {
    if (!showFlyout) return;
    const flyEl = flyoutRef.current;
    if (flyEl) (focusableItems(flyEl)[0] ?? flyEl).focus();
  }, [showFlyout]);

  // Outside pointer-down (outside BOTH surfaces + the anchor) / scroll / resize
  // close the menu.
  useEffect(() => {
    if (!open) return;
    const onPointerDown = (e: PointerEvent) => {
      const target = e.target as Node;
      if (menuRef.current?.contains(target)) return;
      if (flyoutRef.current?.contains(target)) return;
      if (anchorRef.current?.contains(target)) return;
      onClose();
    };
    const onResize = () => {
      // Mobile browsers resize the viewport when the software keyboard opens.
      // Dismissing here makes inputs hosted by a menu (such as the chat label
      // editor) disappear as soon as they receive focus. Keep the surface open
      // while one of its editable controls owns focus; normal viewport resizes
      // still dismiss it.
      const active = document.activeElement;
      const editingInMenu =
        isEditableControl(active) &&
        (menuRef.current?.contains(active) || flyoutRef.current?.contains(active));
      if (!editingInMenu) onClose();
    };
    // Close on scroll ONLY when the scrolling container contains the anchor —
    // that's the scroll that moves the button the menu is positioned against.
    // The capture-phase window listener sees every element's scroll, so an
    // unrelated scroller (the transcript's snap-to-bottom when a background
    // conversation load lands) must not yank a just-opened menu away.
    const onScroll = (e: Event) => {
      const t = e.target;
      const anchor = anchorRef.current;
      if (anchor && t instanceof Node && !t.contains(anchor)) return;
      // A browser may deliver the scroll event from revealing the anchor
      // AFTER its click has opened this menu. That queued event does not move
      // the anchor relative to where we just positioned the menu. Closing on
      // it makes a first click flash the menu away, especially in a long rail.
      // Dismiss only when scrolling actually invalidates our placement.
      const positioned = positionedAnchorRef.current;
      const current = anchor?.getBoundingClientRect();
      if (positioned && current && positioned.top === current.top && positioned.left === current.left) return;
      onClose();
    };
    document.addEventListener("pointerdown", onPointerDown, true);
    window.addEventListener("resize", onResize);
    window.addEventListener("scroll", onScroll, true);
    return () => {
      document.removeEventListener("pointerdown", onPointerDown, true);
      window.removeEventListener("resize", onResize);
      window.removeEventListener("scroll", onScroll, true);
    };
  }, [open, onClose, anchorRef]);

  const onMenuKeyDown = useCallback(
    (e: React.KeyboardEvent<HTMLDivElement>) => {
      handleMenuKeys(e, menuRef.current, () => {
        anchorRef.current?.focus(); // return focus synchronously before unmount
        onClose();
      });
    },
    [onClose, anchorRef],
  );

  const onFlyoutKeyDown = useCallback(
    (e: React.KeyboardEvent<HTMLDivElement>) => {
      handleMenuKeys(e, flyoutRef.current, () => {
        flyoutAnchorRef?.current?.focus(); // return focus to the trigger item
        onFlyoutClose?.();
      });
    },
    [flyoutAnchorRef, onFlyoutClose],
  );

  if (!open || typeof document === "undefined") return null;

  return createPortal(
    <>
      <div
        ref={menuRef}
        role="menu"
        aria-label={label}
        tabIndex={-1}
        onKeyDown={onMenuKeyDown}
        style={{ position: "fixed", visibility: "hidden" }}
        className={["z-(--layer-popover)", SURFACE_CLASS, className ?? ""].join(" ")}
      >
        {children}
      </div>
      {showFlyout ? (
        <div
          ref={flyoutRef}
          role="menu"
          aria-label={flyoutLabel}
          tabIndex={-1}
          onKeyDown={onFlyoutKeyDown}
          style={{ position: "fixed", visibility: "hidden" }}
          className={["z-[calc(var(--layer-popover)+1)]", SURFACE_CLASS].join(" ")}
        >
          {flyout}
        </div>
      ) : null}
    </>,
    document.body,
  );
}

// MenuItem — a single actionable row (role="menuitem"). `icon` is a core-icons
// sprite name; `trailing` renders at the row's end (caret, check, badge).
// `description` renders the design's two-line item (.conv-menu-item.two-line):
// the icon top-aligns and a smaller muted line wraps under the label.
export function MenuItem({
  icon,
  children,
  description,
  onClick,
  danger,
  disabled,
  trailing,
  ariaHasPopup,
  ariaExpanded,
  className,
  testId,
  current,
  title,
}: {
  icon?: ReactNode;
  children: ReactNode;
  description?: ReactNode;
  // A longer explanation shown on hover, for an item whose row stays one line.
  title?: string;
  onClick?: (e: React.MouseEvent<HTMLButtonElement>) => void;
  danger?: boolean;
  disabled?: boolean;
  trailing?: ReactNode;
  ariaHasPopup?: boolean;
  ariaExpanded?: boolean;
  className?: string;
  testId?: string;
  // The item leads to the page being shown: exposed as aria-current="page",
  // so a screen reader announces it (a style alone would not).
  current?: boolean;
}) {
  return (
    <button
      type="button"
      role="menuitem"
      data-testid={testId}
      title={title}
      aria-current={current ? "page" : undefined}
      disabled={disabled}
      aria-haspopup={ariaHasPopup}
      aria-expanded={ariaExpanded}
      onClick={onClick}
      className={[
        "flex w-full gap-2 rounded-[0.4rem] px-2 py-1.5 text-left text-[0.82rem] transition any-pointer-coarse:min-h-11",
        description ? "items-start" : "items-center",
        "focus-visible:bg-[var(--color-overlay-soft)] focus-visible:outline-none",
        disabled ? "cursor-not-allowed opacity-50" : "",
        danger
          ? "text-[var(--color-danger)] hover:bg-[color-mix(in_srgb,var(--color-danger)_14%,transparent)]"
          : "text-[var(--color-text-secondary)] hover:bg-[var(--color-overlay-soft)] hover:text-[var(--color-text-primary)]",
        className ?? "",
      ].join(" ")}
    >
      {icon ? (
        <span
          className={[
            "grid size-4 shrink-0 place-items-center text-current",
            description ? "mt-[0.14rem]" : "",
          ].join(" ")}
        >
          {icon}
        </span>
      ) : null}
      {description ? (
        <span className="grid min-w-0 flex-1 gap-[0.12rem]">
          <span className="truncate">{children}</span>
          <span className="whitespace-normal text-[0.67rem] leading-[1.35] text-[var(--color-text-muted)]">
            {description}
          </span>
        </span>
      ) : (
        <span className="min-w-0 flex-1 truncate">{children}</span>
      )}
      {trailing ? <span className="ml-auto shrink-0">{trailing}</span> : null}
    </button>
  );
}

export function MenuSeparator() {
  // <hr> is the native separator: it carries the implicit `separator` role that
  // the ARIA menu pattern expects between groups of menuitems, so the divider
  // stays exposed to assistive tech without a hand-written role. border-0
  // cancels the UA/preflight rule so the 1px line is the h-px background only.
  // A divider separates two groups: one that would open or close the menu,
  // or directly follow another (the group between them drew nothing for this
  // account, e.g. the sidebar items on a read-only one), is not drawn.
  return <hr className="my-1 h-px border-0 bg-[var(--color-border)] first:hidden last:hidden [&+hr]:hidden" />;
}

export default Menu;
