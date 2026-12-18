import { t as tr } from "@/app/lib/i18n";
import { useRef } from "react";
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { useIsAdmin } from "@/app/settings/useIsAdmin";
import { Button } from "@/components/ui/button";
import { CloseButton } from "@/app/shared/ui/CloseButton";
import { passEscapeOn, useCloseOnLeftOverEscape } from "@/app/shared/ui/escapeLayers";
import { Link } from "@/app/lib/Link";
import { SidebarEditor } from "./SidebarEditor";
import { useCustomizeAccess } from "./useCanCustomize";
import { isBuiltinLayout } from "./layout";
import {
  resetSidebarLayout,
  loadOwnSidebar,
  retrySidebarSave,
  setSidebarCustomizerOpen,
  setSidebarLayout,
  takeSidebarCustomizerOpener,
  useSidebar,
  useSidebarCustomizerOpen,
} from "./store";

// SidebarCustomizer — the Customize panel (docs/SIDEBAR.md). It slides in from
// the right WITHOUT covering the rail: it is a non-modal sheet, so the rail
// stays visible and usable beside it and every edit shows there as it is made
// (a live preview that is also the real thing). Edits save to the account a
// moment after the last one; "Reset" returns to the workspace default.

// Closing the panel (Escape, its close button, Done) puts the focus back on
// the control that opened it: the account menu's button, or the gear for its
// "More options" (openSidebarCustomizer names it). Radix would put it on the
// sheet's trigger, and this sheet has none, so the focus fell to the page,
// and the next Tab started from its top. Only a focus that went nowhere is
// moved: one the person put somewhere else while the panel stayed open (a
// click in the sidebar beside it) is theirs, and so is a page the panel's
// own link went to. If the opener is gone or hidden (the sidebar collapsed
// under the panel), the focus goes to the sidebar's first control, the
// nearest place to where the person was.
function returnFocusAfterClose(opener: HTMLElement | null) {
  if (!opener) return;
  const at = document.activeElement;
  if (at !== null && at !== document.body && at !== document.documentElement) return;
  // A control that is not drawn (display: none, hidden, in a closed drawer)
  // refuses the focus: asking is the test, and the first that takes it wins.
  const take = (el: HTMLElement, preventScroll = false) => {
    if (!el.isConnected) return false;
    el.focus({ preventScroll });
    return document.activeElement === el;
  };
  if (take(opener)) return;
  const sidebar =
    (opener.isConnected ? opener.closest<HTMLElement>("aside") : null) ??
    document.querySelector<HTMLElement>("[data-rail-body]")?.closest<HTMLElement>("aside") ??
    null;
  const controls = sidebar?.querySelectorAll<HTMLElement>(
    'button:not([disabled]), input:not([disabled]), [href], [tabindex]:not([tabindex="-1"])',
  );
  for (const el of Array.from(controls ?? [])) if (take(el, true)) return;
}

export function SidebarCustomizer() {
  const open = useSidebarCustomizerOpen();
  const contentRef = useRef<HTMLDivElement | null>(null);
  useCloseOnLeftOverEscape(open, () => setSidebarCustomizerOpen(false));
  const { layout, source, status, saving, saveError, workspace } = useSidebar();
  const isAdmin = useIsAdmin() === "admin";
  const { canCustomize, account, retry: retryAccount } = useCustomizeAccess();
  const following = source !== "user";
  const resetTarget = workspace ? tr("your workspace's default") : tr("fleet's default");
  const atDefault = following || (workspace ? false : isBuiltinLayout(layout));

  return (
    <Sheet open={open} onOpenChange={setSidebarCustomizerOpen} modal={false}>
      {open ? (
        <SheetContent
          side="right"
          data-testid="sidebar-customizer"
          // Non-modal: a click on the rail (to try a shortcut) must not close
          // the panel. Escape and the close button still do.
          onInteractOutside={(e) => e.preventDefault()}
          // With the focus outside it (in the sidebar, or a menu, dialog or
          // rename field opened there), an Escape is first for what has the
          // focus: Radix asks the panel first, so it passes the key on, and
          // closes only if nothing took it (escapeLayers.ts).
          ref={contentRef}
          onEscapeKeyDown={(e) => passEscapeOn(e, contentRef.current)}
          // Radix calls this a moment after the panel has gone (a timer).
          onCloseAutoFocus={(e) => {
            e.preventDefault();
            returnFocusAfterClose(takeSidebarCustomizerOpener());
          }}
          className="w-full gap-0 p-0 sm:max-w-[27rem]"
          // Flag's own close button says "Close" in English to a screen
          // reader; ours says it in the interface language.
          showCloseButton={false}
        >
          <SheetHeader className="gap-1 border-b border-[var(--color-border)] px-5 pb-4 pt-5">
            <SheetTitle>{tr("Customize sidebar")}</SheetTitle>
            <SheetDescription className="text-[0.8rem] leading-snug">
              {tr("Changes show in your sidebar as you make them.")}
            </SheetDescription>
            {isAdmin ? (
              // Two sidebars an admin can edit: their own (here) and the one
              // everyone starts from (Settings → Admin → Sidebar).
              <nav aria-label={tr("Which sidebar")} className="seg-fill mt-2" data-testid="sidebar-scope">
                <span className="seg">
                  <span>
                    <span aria-current="page" className="seg-option inline-flex items-center justify-center">
                      {tr("My sidebar")}
                    </span>
                  </span>
                  <span>
                    <Link
                      href="/settings/admin/sidebar"
                      data-testid="sidebar-scope-workspace"
                      onClick={() => {
                        // Off to another page: the focus is that page's to place.
                        takeSidebarCustomizerOpener();
                        setSidebarCustomizerOpen(false);
                      }}
                      className="seg-option inline-flex items-center justify-center no-underline"
                    >
                      {tr("Workspace default")}
                    </Link>
                  </span>
                </span>
              </nav>
            ) : null}
            <p className="mt-1 flex flex-wrap items-center gap-2 text-[0.72rem] text-[var(--color-text-muted)]" data-testid="sidebar-save-state">
              {status === "loading" ? (
                <span>{tr("Loading your sidebar…")}</span>
              ) : status === "unavailable" ? (
                <>
                  <span role="alert" className="text-[var(--color-status-warning-fg)]" data-testid="sidebar-unavailable">
                    {tr("Your sidebar couldn't be loaded, so it can't be changed right now.")}
                  </span>
                  <button
                    type="button"
                    onClick={() => void loadOwnSidebar()}
                    className="rounded px-1 font-medium text-[var(--color-text-primary)] underline underline-offset-2"
                  >
                    {tr("Try again")}
                  </button>
                </>
              ) : account === "failed" ? (
                <>
                  <span role="alert" data-testid="sidebar-account-unknown">
                    {tr("Couldn't check your account, so your sidebar can't be changed right now.")}
                  </span>
                  <button
                    type="button"
                    onClick={retryAccount}
                    className="rounded px-1 font-medium text-[var(--color-text-primary)] underline underline-offset-2"
                  >
                    {tr("Try again")}
                  </button>
                </>
              ) : account === "viewer" ? (
                <span data-testid="sidebar-read-only">
                  {tr("Your account is read-only, so your sidebar can't be changed.")}
                </span>
              ) : saveError ? (
                <>
                  <span role="alert" className="text-[var(--color-danger)]">
                    {tr("Couldn't save your sidebar.")}
                  </span>
                  <button
                    type="button"
                    onClick={retrySidebarSave}
                    className="rounded px-1 font-medium text-[var(--color-text-primary)] underline underline-offset-2"
                  >
                    {tr("Try again")}
                  </button>
                </>
              ) : saving ? (
                <span>{tr("Saving…")}</span>
              ) : following ? (
                <span>
                  {workspace
                    ? tr("You're using your workspace's default sidebar.")
                    : tr("You're using fleet's default sidebar.")}
                </span>
              ) : (
                <span className="inline-flex items-center gap-1">
                  <span className="size-1.5 rounded-full bg-[var(--color-status-success-fg)]" aria-hidden="true" />
                  {tr("Saved to your account, on every device.")}
                </span>
              )}
            </p>
          </SheetHeader>
          <div className="min-h-0 flex-1 overflow-y-auto px-5 py-4">
            {/* A disabled fieldset turns off every control in the editor at
                once for a read-only account (it can still look). */}
            <fieldset disabled={!canCustomize} className="m-0 min-w-0 border-0 p-0">
              <SidebarEditor layout={layout} onChange={canCustomize ? setSidebarLayout : () => {}} mode="user" isAdmin={isAdmin} />
            </fieldset>
          </div>
          <div className="flex items-center gap-2 border-t border-[var(--color-border)] px-5 py-3">
            <Button
              type="button"
              variant="ghost"
              size="sm"
              data-testid="sidebar-reset"
              disabled={atDefault || !canCustomize}
              onClick={resetSidebarLayout}
              title={tr("Go back to {0}", [resetTarget])}
            >
              {tr("Reset to default")}
            </Button>
            <Button
              type="button"
              size="sm"
              className="ml-auto px-4"
              data-testid="sidebar-done"
              onClick={() => setSidebarCustomizerOpen(false)}
            >
              {tr("Done")}
            </Button>
          </div>
          {/* Last, where Flag puts its own: after the panel's controls in
              the tab order. The box places it (CloseButton's .hit-area is
              position: relative, which a class on the button would lose to). */}
          <div className="absolute right-4 top-4">
            <CloseButton
              label={tr("Close")}
              testId="sidebar-customizer-close"
              onClick={() => setSidebarCustomizerOpen(false)}
            />
          </div>
        </SheetContent>
      ) : null}
    </Sheet>
  );
}
