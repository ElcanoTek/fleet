import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
  type ReactNode,
  type RefObject,
} from "react";
import { isTopDialogLayer, pushDialogLayer } from "./dialogStack";
import { installFocusRescue } from "./focusRescue";
import { useDialogDismiss } from "./useDialogDismiss";

// DialogShell — the one modal-dialog base for the chat and settings surfaces.
//
// Every centred dialog in those two surfaces used to hand-roll its own
// overlay, and half of them hand-rolled it wrong: the panel was
// `bg-[color-mix(in_srgb,var(--composer-surface)_94%,black)]`, and
// --composer-surface is a *gradient*, so the color-mix() never resolves, the
// background declaration is dropped, and the "panel" is transparent. The chat
// behind it read straight through the Memories modal, the Shortcuts overlay
// and four confirms — body copy competing with a dense message or an email
// body underneath. That is why the panel surface, the shadow and the radius
// live HERE and are not props: the fix has to be un-reinventable.
//
// What the shell owns: the fixed overlay, the named click-to-dismiss scrim,
// the OPAQUE --color-surface-1 panel with
// the house shadow/radius/border, the modal enter animation,
// role="dialog"/aria-modal on the panel (the panel is what a screen reader
// should enter, not the full-screen wrapper), Escape-to-dismiss, and moving
// focus into the panel on open / back to the opener on close, and trapping
// Tab within the top panel. Escape provides keyboard dismissal; the scrim
// stays outside the tab order so focus never leaves the modal.
//
// What each consumer still owns: sizing and inner layout (max-w-*, max-h-*,
// padding, flex/grid, overflow) via `className`, its own accessible name, and
// everything inside the panel.
//
// Tab stays within the top shell, including when dialogs stack. The
// orchestrator's `.modal-overlay` dialogs and the three portalled full-bleed
// "sheet" dialogs (PromptLibrary, DownloadChatDialog, SavePromptDialog) are
// deliberately not on this base either; see the notes on those files.

// Mounted shells, in mount order (outermost first). Escape dismisses exactly
// ONE layer — the last one mounted — because a dialog summoned from inside
// another (the project settings dialog's confirms, the memories modal's "move
// to team learnings" picker) must not take its parent down with it. Every
// shell listens on `document`, and stopPropagation does not stop a sibling
// listener on the same node, so the "am I on top?" test has to be explicit.
//
// Mount order rather than DOM order: the promote-memory dialog is rendered
// *before* the memories modal it is summoned from and paints above it on
// z-index alone, so document order would answer the wrong dialog. Mount order
// rather than z-index: two dialogs on the same layer stack by which opened
// last, which is what the reader means by "the one on top".
export type DialogShellProps = {
  // Accessible name. Pass `label` for a titled dialog, or `labelledBy` when
  // the dialog's own copy is the name (the confirm shape whose body IS the
  // question).
  label?: string;
  labelledBy?: string;
  describedBy?: string;
  // Accessible name for the scrim's dismiss affordance, e.g. "Close projects".
  // Optional when dismissible is false.
  scrimLabel?: string;
  onDismiss: () => void;
  // False for blocking gates that cannot be dismissed by Escape or clicking
  // the scrim (e.g. SessionExpiredModal). Defaults to true.
  dismissible?: boolean;
  // Every layer is on the dialog layer or above it (the stacking layers in
  // globals.css), so a dialog covers the sidebar wherever the sidebar floats
  // over the page and wherever the dialog was opened from. The shell used to
  // sit at z-50, under the 640–900px overlay sidebar (z-[380]/z-[390]): a
  // dialog opened from the sidebar there was drawn behind it and the
  // sidebar's scrim took its clicks, unless that dialog had asked for a
  // "rail" layer of its own.
  // "stacked" paints above ordinary modal peers — for a dialog summoned from
  // inside another one, where equal z-index leaves DOM order to decide.
  // "topmost" is on the popover layer, above every other dialog and the
  // full-screen pickers: the Autonomous mode confirmation can open over the
  // Patrol Launchpad, and it and the approval modes explainer (#2170) must
  // clear whatever dialog is open under them.
  layer?: "modal" | "stacked" | "topmost";
  // "top" hangs the panel below the viewport top (the shortcuts overlay)
  // instead of centring it.
  align?: "center" | "top";
  // Panel sizing and inner layout only — the surface is not negotiable.
  className?: string;
  // Where focus lands on open. Defaults to the panel itself.
  initialFocusRef?: RefObject<HTMLElement | null>;
  // Optional explicit element to restore focus to on close when the trigger
  // unmounted on activation (e.g. an overflow menu item).
  returnFocusRef?: RefObject<HTMLElement | null>;
  // data-testid on the PANEL (the thing tests assert about).
  testId?: string;
  // Below sm, fill the viewport edge to edge as a full-height sheet — the
  // Tools library's phone shape — instead of a floating card with a gutter.
  // The consumer pads its own header/footer for the safe areas.
  sheetOnPhone?: boolean;
  children: ReactNode;
};

export function DialogShell({
  label,
  labelledBy,
  describedBy,
  scrimLabel,
  onDismiss,
  dismissible = true,
  layer = "modal",
  align = "center",
  className,
  initialFocusRef,
  returnFocusRef,
  testId,
  sheetOnPhone = false,
  children,
}: DialogShellProps) {
  const panelRef = useRef<HTMLDivElement | null>(null);

  // Register/unregister in the shared dialog stack for Escape and Tab ordering.
  useEffect(() => pushDialogLayer(panelRef), []);

  // onDismiss through a ref so `dismiss` stays stable: useDialogDismiss
  // re-arms its listener whenever its callback changes, and a parent
  // re-render hands us a fresh closure on every keystroke.
  // A layout effect, not a passive one: it runs in the same commit that
  // painted the new state, so an Escape pressed right after (a launch error
  // appearing, say) reaches the CURRENT onDismiss, never the previous render's.
  const onDismissRef = useRef(onDismiss);
  useLayoutEffect(() => {
    onDismissRef.current = onDismiss;
  });
  const dismiss = useCallback(() => {
    if (!isTopDialogLayer(panelRef)) return;
    onDismissRef.current();
  }, []);
  const onTop = useCallback(() => isTopDialogLayer(panelRef), []);
  useDialogDismiss(dismissible, dismiss, onTop);

  useEffect(() => {
    const onTab = (event: KeyboardEvent) => {
      if (event.key !== "Tab" || event.defaultPrevented) return;
      if (!isTopDialogLayer(panelRef)) return;
      const panel = panelRef.current;
      if (!panel) return;
      const controls = Array.from(panel.querySelectorAll<HTMLElement>(
        'a[href], button, textarea, input, select, [tabindex], [contenteditable="true"]',
      )).filter((node) =>
        node.tabIndex >= 0 &&
        !node.matches(":disabled") &&
        !node.closest('[inert], [hidden], [aria-hidden="true"]') &&
        node.getClientRects().length > 0 &&
        getComputedStyle(node).visibility !== "hidden",
      );
      const first = controls[0];
      const last = controls[controls.length - 1];
      const active = document.activeElement;
      if (!first) {
        event.preventDefault();
        panel.focus();
      } else if (event.shiftKey && (active === first || active === panel || !panel.contains(active))) {
        event.preventDefault();
        last.focus();
      } else if (!event.shiftKey && (active === last || active === panel || !panel.contains(active))) {
        event.preventDefault();
        first.focus();
      }
    };
    document.addEventListener("keydown", onTab);
    return () => document.removeEventListener("keydown", onTab);
  }, []);

  // A control that takes the focus away with it (removed, or disabled while
  // busy) leaves the focus on the panel, not on the page behind the dialog
  // (focusRescue.ts).
  useEffect(() => {
    const panel = panelRef.current;
    if (!panel) return;
    return installFocusRescue(panel, () => isTopDialogLayer(panelRef));
  }, []);

  // Focus moves into the dialog on open and back to whatever opened it on
  // close, so a keyboard user resumes where they were instead of at the top of
  // the page behind. A trigger that the action removed simply cannot take it
  // back — the browser falls back to the document, which is where focus used
  // to sit for the whole life of these dialogs anyway.
  useEffect(() => {
    const opener = (
      typeof document !== "undefined" ? document.activeElement : null
    ) as HTMLElement | null;
    const returnFocus = returnFocusRef?.current ?? null;
    (initialFocusRef?.current ?? panelRef.current)?.focus();
    return () => (returnFocus ?? opener)?.focus?.();
  }, [initialFocusRef, returnFocusRef]);

  return (
    <div
      className={[
        "fixed inset-0 flex justify-center",
        sheetOnPhone ? "px-0 sm:px-4" : "px-4",
        layer === "topmost"
          ? "z-(--layer-popover)"
          : layer === "stacked"
            ? "z-(--layer-dialog-stacked)"
            : "z-(--layer-dialog)",
        align === "top" ? "items-start pt-[10vh]" : "items-center",
      ].join(" ")}
    >
      {dismissible ? (
        <button
          aria-label={scrimLabel}
          className="absolute inset-0 bg-[var(--color-overlay-strong)] backdrop-blur-[2px]"
          type="button"
          tabIndex={-1}
          onClick={onDismiss}
        />
      ) : (
        <div
          aria-hidden="true"
          className="absolute inset-0 bg-[var(--color-overlay-strong)] backdrop-blur-[2px]"
        />
      )}
      <div
        ref={panelRef}
        tabIndex={-1}
        role="dialog"
        aria-modal="true"
        aria-label={label}
        aria-labelledby={labelledBy}
        aria-describedby={describedBy}
        data-testid={testId}
        className={[
          // The opaque surface is the point of this component. --color-surface-1
          // is a solid value in both themes (#241b31 / #ffffff), so nothing
          // behind the panel can compete with what is inside it.
          "motion-safe:animate-pop-up-base relative z-10 w-full rounded-[1.25rem] border border-[var(--color-border-strong)] bg-[var(--color-surface-1)] shadow-[var(--shadow-md)] outline-none",
          sheetOnPhone ? "max-sm:rounded-none max-sm:border-0" : "",
          className ?? "",
        ]
          .join(" ")
          .trim()}
      >
        {children}
      </div>
    </div>
  );
}

export default DialogShell;
