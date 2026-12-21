import { test, expect } from "@playwright/test";
import type { Page, Route } from "@playwright/test";
import { loginViaCookie } from "./_session";
import { mockShellBasics } from "./_mocks";

// FU-83 (QA #2102): after a failed sign-in, Settings → Connections showed the
// callback's ?error= code as it came ("La autorización ha fallado:
// backend_unreachable"). Through the real gateway's callback and the shipped
// bundle, the toast says what happened, in the interface language. The
// harness has no chat backend behind the gateway, so a code+state callback
// ends in fleet's own backend_unreachable.

async function mockConnections(page: Page) {
  await mockShellBasics(page);
  await page.route("**/api/mcp-servers", (r: Route) => r.fulfill({ json: { servers: [] } }));
  await page.route("**/api/connector-prefs", (r: Route) => r.fulfill({ json: { prefs: [] } }));
  await page.route("**/api/mcp-catalog", (r: Route) =>
    r.fulfill({ json: { bundled: [], third_party: [], remote_mcp_enabled: true } }),
  );
  await page.route("**/api/remote-mcp-servers", (r: Route) =>
    r.fulfill({ json: { servers: [], shares: {}, shared_with_me: [] } }),
  );
}

const cases = [
  {
    language: "en",
    callback: "?error=access_denied&error_description=The+user+declined",
    toast: "Access wasn’t granted: the sign-in was cancelled, or the service refused it. To connect, sign in again and allow access. If you can’t, tell your administrator.",
    absent: "The user declined",
  },
  {
    language: "es",
    callback: "?code=c1&state=s1",
    toast: "El servidor no pudo terminar el inicio de sesión. Vuelve a intentar iniciar sesión en un momento. Si vuelve a fallar, avisa a tu administrador.",
    absent: "backend_unreachable",
  },
  {
    language: "pt",
    callback: "?error=admin_policy_enforced",
    toast: "O serviço recusou o login com o código de erro admin_policy_enforced. Tente entrar novamente. Se falhar de novo, avise o seu administrador.",
    absent: "A autorização falhou",
  },
  {
    // Not shaped like a code: the gateway passes it on as authorization_failed.
    language: "en",
    callback: "?error=visit_https://evil.example/unlock",
    toast: "The sign-in couldn’t be completed. Try signing in again. If it fails again, tell your administrator.",
    absent: "evil.example",
  },
] as const;

for (const c of cases) {
  test(`${c.language} ${c.callback}: a failed sign-in says why in the interface language`, async ({ page, context }) => {
    await loginViaCookie(context);
    await context.addInitScript((code) => localStorage.setItem("elcano.language", code), c.language);
    await mockConnections(page);
    await page.goto(`/api/oauth/mcp/callback${c.callback}`);
    await expect(page.getByRole("alert").filter({ hasText: c.toast })).toBeVisible({ timeout: 15_000 });
    await expect(page.getByText(c.absent)).toHaveCount(0);
    await expect(page).toHaveURL(/\/settings\/connections$/);
  });
}
