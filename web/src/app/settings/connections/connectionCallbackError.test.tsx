import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { useEffect } from "react";
import { LANGUAGES } from "@/app/lib/i18n";
import { ToastProvider, useToast } from "@/app/shared/ui/Toast";

// FU-83 (QA #2102): after a failed sign-in, Settings → Connections showed the
// callback's ?error= code as it came ("La autorización ha fallado:
// backend_unreachable"). Each code fleet's gateway writes, and the standard
// codes a service sends, now read as a sentence in the interface language;
// any other code a service sends is shown inside a general message, and text
// that is not a code is not shown at all.

afterEach(() => {
  cleanup();
  window.history.replaceState(null, "", "/");
  vi.resetModules();
});

async function messageIn(language: string) {
  window.history.replaceState(null, "", `/?lang=${language}`);
  vi.resetModules();
  return (await import("./connectionCallbackError")).connectionCallbackErrorText;
}

// Every code internal/webui's mcpOAuthErrors holds (TestMCPOAuthErrorsWorded
// keeps that list and FLEET_ERRORS together).
const FLEET_CODES = ["missing_code_or_state", "backend_unreachable", "authorization_failed", "remote_mcp_disabled"];

const FAILED = "The sign-in couldn’t be completed. Try signing in again. If it fails again, tell your administrator.";

describe("connectionCallbackErrorText", () => {
  it("words each code fleet's gateway writes", async () => {
    const message = await messageIn("en");
    expect(Object.fromEntries(FLEET_CODES.map((code) => [code, message(code)]))).toEqual({
      missing_code_or_state: "The service sent you back without finishing the sign-in. Try signing in again.",
      backend_unreachable: "The server couldn’t finish the sign-in. Try signing in again in a moment. If it fails again, tell your administrator.",
      authorization_failed: FAILED,
      remote_mcp_disabled: "Connecting hosted servers isn’t enabled on this workspace yet — ask your administrator to turn on remote MCP connections.",
    });
  });

  it("words the standard codes a service sends", async () => {
    const message = await messageIn("en");
    expect(message("access_denied")).toBe(
      "Access wasn’t granted: the sign-in was cancelled, or the service refused it. To connect, sign in again and allow access. If you can’t, tell your administrator.",
    );
    const busy = "The service couldn’t handle the sign-in right now. Wait a moment, then try signing in again.";
    expect(message("server_error")).toBe(busy);
    expect(message("temporarily_unavailable")).toBe(busy);
    for (const code of [
      "invalid_request",
      "unauthorized_client",
      "unsupported_response_type",
      "invalid_scope",
      "invalid_target",
      "invalid_client",
      "invalid_resource",
    ]) {
      expect(message(code)).toBe(
        `The service turned down this connection’s sign-in request (${code}). If you added this connection, check its settings. Otherwise, ask your administrator to check them.`,
      );
    }
  });

  it("shows another code a service sends inside a general message", async () => {
    const message = await messageIn("en");
    for (const code of [
      "admin_policy_enforced",
      "OAUTH_APP_BLOCKED",
      "consent_required",
      "invalid_team_for_non_distributed_app",
      "x".repeat(64),
    ]) {
      expect(message(code)).toBe(
        `The service refused the sign-in with the error code ${code}. Try signing in again. If it fails again, tell your administrator.`,
      );
    }
  });

  it("does not show text that is not a code", async () => {
    const message = await messageIn("en");
    // A link can carry any text in ?error=: a sentence, a domain, a phone
    // number, markup, an overlong value read as the general failure,
    // without the text. A code starts with a letter and holds only letters,
    // digits and underscores.
    for (const value of [
      "Your account is locked. Call the help desk",
      "visit_https://evil.example/unlock",
      "evil.example",
      "call:+1-800-555-0100",
      "1-800-555-0100",
      "Account.locked.call.1-800-555-0100",
      "x.y-z",
      "_access_denied",
      "bad\"code",
      "<b>locked</b>",
      "x".repeat(65),
      "line\nbreak",
    ]) {
      expect(message(value), value).toBe(FAILED);
    }
  });

  it("is null when the address carries no code", async () => {
    const message = await messageIn("en");
    expect(message(null)).toBeNull();
    expect(message("")).toBeNull();
  });

  it("reads in the interface language", async () => {
    const es = await messageIn("es");
    expect(es("backend_unreachable")).toBe(
      "El servidor no pudo terminar el inicio de sesión. Vuelve a intentar iniciar sesión en un momento. Si vuelve a fallar, avisa a tu administrador.",
    );
    expect(es("admin_policy_enforced")).toBe(
      "El servicio rechazó el inicio de sesión con el código de error admin_policy_enforced. Vuelve a intentar iniciar sesión. Si vuelve a fallar, avisa a tu administrador.",
    );
    const pt = await messageIn("pt");
    expect(pt("access_denied")).toBe(
      "O acesso não foi concedido: o login foi cancelado ou o serviço o recusou. Para conectar, entre novamente e permita o acesso. Se não conseguir, avise o seu administrador.",
    );
    expect(pt("invalid_scope")).toBe(
      "O serviço recusou a solicitação de login desta conexão (invalid_scope). Se foi você quem adicionou esta conexão, verifique as configurações dela. Caso contrário, peça ao seu administrador para verificá-las.",
    );

    const english = await messageIn("en");
    for (const { value: language } of LANGUAGES) {
      if (language === "en") continue;
      const message = await messageIn(language);
      for (const code of [...FLEET_CODES, "access_denied", "server_error", "invalid_scope", "admin_policy_enforced"]) {
        expect(message(code), `${language} ${code}`).not.toBe(english(code));
      }
    }
  });

  it("is shown as text, never as markup", async () => {
    const message = await messageIn("en");
    function Show() {
      const { showToast } = useToast();
      useEffect(() => {
        showToast(message("<img/src=x/onerror=alert(1)>") ?? "", "error", 0);
        showToast(message("<b>x</b>") ?? "", "error", 0);
      }, [showToast]);
      return null;
    }
    render(
      <ToastProvider>
        <Show />
      </ToastProvider>,
    );
    const shown = await screen.findAllByRole("alert");
    expect(shown.map((toast) => toast.textContent)).toEqual([FAILED, FAILED]);
    expect(document.querySelector("img, b")).toBeNull();
    // A toast that stays until it is dismissed (duration 0) has a button
    // that dismisses it. (The page itself shows the callback's message as a
    // notice at the top of the section: ConnectionsPage tests.)
    fireEvent.click(within(shown[0]).getByRole("button", { name: "Dismiss notification" }));
    await waitFor(() => expect(screen.getAllByRole("alert")).toHaveLength(1));
  });
});
