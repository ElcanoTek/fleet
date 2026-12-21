import { t } from "@/app/lib/i18n";

// Why a connection's sign-in failed, from the ?error= code the OAuth callback
// (handleMCPOAuthCallback, internal/webui) sends Settings → Connections back
// with. The page showed that code as it came ("La autorización ha fallado:
// backend_unreachable", QA #2102); each one now has a sentence that says
// what happened and what to do, in the interface language.

// FLEET_ERRORS words every code fleet's gateway writes itself (mcpOAuthErrors
// in internal/webui/mcp_oauth_errors.go). TestMCPOAuthErrorsWorded reads this
// map's keys and fails when they and that list differ, so a new code is added
// to both.
const FLEET_ERRORS: Readonly<Record<string, string>> = {
  missing_code_or_state: t("The service sent you back without finishing the sign-in. Try signing in again."),
  backend_unreachable: t("The server couldn’t finish the sign-in. Try signing in again in a moment. If it fails again, tell your administrator."),
  authorization_failed: t("The sign-in couldn’t be completed. Try signing in again. If it fails again, tell your administrator."),
  remote_mcp_disabled: t("Connecting hosted servers isn’t enabled on this workspace yet — ask your administrator to turn on remote MCP connections."),
};

// The service's own codes, passed on as it sent them: an authorization
// endpoint's errors (RFC 6749 §4.1.2.1), invalid_target (RFC 8707 §2), which
// an MCP server's authorization server answers for the resource a connection
// asks a token for, and two Microsoft Entra ID sends when the app
// registration behind a connection does not fit the request (invalid_client,
// invalid_resource).
const SERVICE_BUSY = t("The service couldn’t handle the sign-in right now. Wait a moment, then try signing in again.");
const PROVIDER_ERRORS: Readonly<Record<string, string>> = {
  // Entra ID also answers access_denied when an organization requires an
  // administrator's consent, which the person signing in cannot give.
  access_denied: t("Access wasn’t granted: the sign-in was cancelled, or the service refused it. To connect, sign in again and allow access. If you can’t, tell your administrator."),
  server_error: SERVICE_BUSY,
  temporarily_unavailable: SERVICE_BUSY,
};
// The connection's setup, not the person signing in, is what these refuse,
// so signing in again does not help: the message names the code for whoever
// set the connection up, the person who added it or an administrator.
const SETUP_ERRORS = new Set([
  "invalid_request",
  "unauthorized_client",
  "unsupported_response_type",
  "invalid_scope",
  "invalid_target",
  "invalid_client",
  "invalid_resource",
]);

// What a service's code looks like: a letter, then letters, digits and
// underscores, up to 64 characters (access_denied, admin_policy_enforced,
// OAUTH_APP_BLOCKED). A link can carry any text in ?error=, so a value of
// another shape (a sentence, a domain, a phone number) is not shown as if the
// service had said it. The gateway applies the same shape before it passes a
// service's code on (providerErrorCode, internal/webui/mcp_oauth_errors.go).
const SERVICE_CODE = /^[A-Za-z][A-Za-z0-9_]{0,63}$/;

/**
 * The sentence Settings → Connections shows for a failed sign-in's ?error=
 * code, or null when the address carries none.
 */
export function connectionCallbackErrorText(code: string | null): string | null {
  if (!code) return null;
  if (Object.hasOwn(FLEET_ERRORS, code)) return FLEET_ERRORS[code];
  if (Object.hasOwn(PROVIDER_ERRORS, code)) return PROVIDER_ERRORS[code];
  if (SETUP_ERRORS.has(code)) {
    return t("The service turned down this connection’s sign-in request ({0}). If you added this connection, check its settings. Otherwise, ask your administrator to check them.", [code]);
  }
  if (SERVICE_CODE.test(code)) {
    return t("The service refused the sign-in with the error code {0}. Try signing in again. If it fails again, tell your administrator.", [code]);
  }
  return FLEET_ERRORS.authorization_failed;
}
