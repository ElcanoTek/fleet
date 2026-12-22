import { useEffect, useId, useRef } from "react";
import { createPortal } from "react-dom";
import { withReturnTo } from "@/app/chat/ui/bootstrapFailure";
import { t as tr } from "@/app/lib/i18n";
import { usePathname } from "@/app/lib/navigation";
import { startSessionExpiryWatch, useSessionExpired } from "@/app/shared/sessionExpiry";
import { DialogShell } from "@/app/shared/ui/DialogShell";
import { Icon } from "@/app/shared/ui/Icon";
import { Button } from "@/components/ui/button";

// Signed-out surfaces: no active session to watch or expire.
function isSignedOutPath(pathname: string): boolean {
  return pathname === "/login" || pathname === "/no-access" || pathname.startsWith("/shared/");
}

// Compute the current page's return_to target for /login?return_to=....
// Deliberately omits window.location.hash: Go's safeReturnPath
// (internal/webui/returnto.go) rejects any return_to carrying a fragment,
// which would drop the link and land on the default start page instead.
function currentReturnTo(): string | null {
  if (typeof window === "undefined") return null;
  const { pathname, search } = window.location;
  if (!pathname || isSignedOutPath(pathname)) return null;
  return `${pathname}${search}`;
}

// SessionExpiredModal sits once in the root layout (App.tsx) alongside
// UpdateNotice. It owns the tab's proactive /api/session watch and shows a
// clear, non-destructive modal whenever the session expires. Two ways back:
//   - "Sign in in a new tab" leaves this page alive. Coming back to it probes
//     /api/session (sessionExpiry.ts), which closes the modal with the draft
//     and its attached files still in the composer.
//   - "Sign in again" navigates this tab. The unsent message text survives in
//     sessionStorage (draftRecovery.ts); attached files cannot.
export function SessionExpiredModal() {
  const pathname = usePathname() ?? "";
  const enabled = !isSignedOutPath(pathname);
  const sessionExpired = useSessionExpired();
  const titleId = useId();
  const descId = useId();
  const signInBtnRef = useRef<HTMLButtonElement | null>(null);

  useEffect(() => {
    if (!enabled) return;
    return startSessionExpiryWatch();
  }, [enabled]);

  if (!enabled || !sessionExpired) return null;

  const handleSignIn = () => {
    window.location.assign(withReturnTo("/login", currentReturnTo()));
  };

  const modal = (
    <DialogShell
      labelledBy={titleId}
      describedBy={descId}
      dismissible={false}
      onDismiss={() => {}}
      layer="topmost"
      initialFocusRef={signInBtnRef}
      testId="session-expired-modal"
      className="flex max-w-[26rem] flex-col overflow-hidden"
    >
      <div className="flex flex-wrap items-start gap-3 border-b border-[var(--color-border)] bg-[var(--gradient-surface-panel)] px-5 py-4">
        <span
          aria-hidden="true"
          className="flex size-9 shrink-0 items-center justify-center rounded-[var(--radius-md)] border border-[var(--color-warning-border)] bg-[var(--color-warning-tint)] text-[var(--color-warning-icon)]"
        >
          <Icon name="lock" className="size-4" />
        </span>
        <div className="flex-1">
          <h2
            id={titleId}
            className="m-0 text-base font-semibold text-[var(--color-text-primary)]"
          >
            {tr("Session expired")}
          </h2>
          <div
            id={descId}
            className="mt-1 space-y-2 text-[0.875rem] leading-relaxed text-[var(--color-text-secondary)]"
          >
            <p className="m-0">{tr("Your session has expired. Sign in again to continue.")}</p>
            <p className="m-0">
              {tr(
                "To keep everything on this page, including attached files, sign in in a new tab, then come back here. Signing in on this page brings back your unsent chat messages, but not attached files or other unsaved changes.",
              )}
            </p>
          </div>
        </div>
      </div>

      <div className="flex flex-wrap items-center justify-end gap-2 px-5 py-3">
        <Button asChild variant="outline" size="sm">
          <a
            href="/login"
            target="_blank"
            rel="noopener noreferrer"
            data-testid="session-expired-signin-new-tab"
          >
            {tr("Sign in in a new tab")}
          </a>
        </Button>
        <Button
          ref={signInBtnRef}
          type="button"
          variant="default"
          size="sm"
          data-testid="session-expired-signin"
          onClick={handleSignIn}
        >
          {tr("Sign in again")}
        </Button>
      </div>
    </DialogShell>
  );

  if (typeof document === "undefined") {
    return modal;
  }
  return createPortal(modal, document.body);
}

export default SessionExpiredModal;
