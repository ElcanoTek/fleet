import { test, expect } from "@playwright/test";
import type { Page, Route } from "@playwright/test";
import { loginViaCookie } from "./_session";
import { mockShellBasics } from "./_mocks";

// FU-75 (QA #2102): why a connection needs its user again is a line the
// server records in English (status_detail, worded by internal/connstatus),
// and Settings → Connections showed it as recorded on Spanish and Portuguese
// pages. Through the real gateway and the shipped bundle, each seat's reason
// reads in the interface language, and stays the server's English in English.

const SIGNED_OUT = "signed out — reconnect to use";
const REJECTED = "the server rejected the stored credential (HTTP 401) — reconnect, or update the key, to use";

function seat(id: string, name: string, detail: string, authKind: string) {
  return {
    id,
    name,
    url: `https://mcp.${name}.example/mcp`,
    transport: "http",
    status: "needs_reauth",
    status_detail: detail,
    auth_kind: authKind,
    account: "",
    is_default: true,
    created_at: 1,
    updated_at: 1,
  };
}

async function mockConnections(page: Page) {
  await mockShellBasics(page);
  await page.route("**/api/mcp-servers", (r: Route) => r.fulfill({ json: { servers: [] } }));
  await page.route("**/api/connector-prefs", (r: Route) => r.fulfill({ json: { prefs: [] } }));
  await page.route("**/api/mcp-catalog", (r: Route) =>
    r.fulfill({ json: { bundled: [], third_party: [], remote_mcp_enabled: true } }),
  );
  await page.route("**/api/remote-mcp-servers", (r: Route) =>
    r.fulfill({
      json: {
        servers: [seat("s1", "notes", SIGNED_OUT, "oauth"), seat("s2", "tickets", REJECTED, "api_key")],
        shares: {},
        shared_with_me: [],
      },
    }),
  );
}

const languages = [
  {
    code: "es",
    signedOut: "sesión cerrada; restablece la conexión para usarla",
    rejected: "el servidor rechazó la credencial guardada (HTTP 401); restablece la conexión o actualiza la clave para usarla",
  },
  {
    code: "pt",
    signedOut: "sessão terminada; restabeleça a ligação para a utilizar",
    rejected: "o servidor recusou a credencial guardada (HTTP 401); restabeleça a ligação ou atualize a chave para a utilizar",
  },
  { code: "en", signedOut: SIGNED_OUT, rejected: REJECTED },
] as const;

for (const language of languages) {
  test(`${language.code}: a seat's status detail reads in the interface language`, async ({ page, context }) => {
    await loginViaCookie(context);
    await mockConnections(page);
    await page.goto(`/settings/connections?lang=${language.code}`);
    await expect(page.getByText(language.signedOut, { exact: true })).toBeVisible({ timeout: 15_000 });
    await expect(page.getByText(language.rejected, { exact: true })).toBeVisible();
    if (language.code !== "en") {
      await expect(page.getByText(SIGNED_OUT, { exact: true })).toHaveCount(0);
      await expect(page.getByText(REJECTED, { exact: true })).toHaveCount(0);
    }
  });
}
