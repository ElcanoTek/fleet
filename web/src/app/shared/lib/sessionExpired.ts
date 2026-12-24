import { t as tr } from "@/app/lib/i18n";
import { redirectToLogin } from "@/app/settings/lib/getGated";

/**
 * sendToSignIn answers a 401 from a control whose session lapsed while it sat
 * open (ADR-0064): no retry can fix that, so it starts the sign-in navigation
 * and returns the line to show until the page changes.
 */
export function sendToSignIn(): string {
  redirectToLogin();
  return tr("Your sign-in expired — taking you to sign in. Nothing was lost.");
}
