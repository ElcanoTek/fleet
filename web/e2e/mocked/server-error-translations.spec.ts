import { test, expect } from "@playwright/test";
import type { Page, Route } from "@playwright/test";
import { loginViaCookie } from "./_session";
import { ADMIN, STUCK_ID, mockAdminChats } from "./_adminChats";

// Mocked e2e for #2105 QA: in Spanish and Portuguese, saving the monthly
// spend limit on /analytics and a setting on Settings → Admin → Features
// showed the server's refusal in English. The routes answer the way Go's
// http.Error does (plain text, with a trailing newline), with the settings
// service's wrapper around the registry's own refusal.

const SETTINGS = [
  {
    key: "monthly_soft_spend_limit_usd",
    kind: "float",
    min: 1,
    max: 1_000_000,
    min_zero_ok: true,
    env_var: "FLEET_MONTHLY_SOFT_SPEND_LIMIT_USD",
    value: "0",
    source: "default",
    default: "0",
  },
  {
    key: "approval_timeout_seconds",
    kind: "int",
    min: 60,
    max: 604800,
    env_var: "FLEET_APPROVAL_TIMEOUT_SECONDS",
    value: "3600",
    source: "default",
    default: "3600",
  },
];

const REFUSALS: Record<string, string> = {
  monthly_soft_spend_limit_usd: 'invalid setting value: monthly_soft_spend_limit_usd: invalid number "abc"\n',
  approval_timeout_seconds:
    "invalid setting value: approval_timeout_seconds: 5 is out of range (must be between 60 and 604800)\n",
};

const EXPECTED = {
  es: {
    limit: 'valor de configuración no válido: monthly_soft_spend_limit_usd: número «abc» no válido',
    timeout:
      "valor de configuración no válido: approval_timeout_seconds: 5 está fuera del intervalo (debe estar entre 60 y 604800)",
  },
  pt: {
    limit: 'valor de configuração inválido: monthly_soft_spend_limit_usd: número «abc» inválido',
    timeout:
      "valor de configuração inválido: approval_timeout_seconds: 5 está fora do intervalo (precisa estar entre 60 e 604800)",
  },
} as const;

// QA #2102 follow-up: Settings → Admin → Chats checks a patrol's new
// schedule with the server (a dry run of the edit), and the server's refusal
// read in English inside the translated sentence: the cron parser's own
// "end of range (61) above maximum (59): 61". The store now words it itself.
const SCHEDULE_REFUSAL =
  'invalid chat schedule: invalid cron expression "61 * * * *": the minute field allows 0 to 59; 61 is out of range\n';

const SCHEDULE_EXPECTED = {
  es: {
    change: "Cambiar horario",
    refusal:
      'programación de chat no válida: expresión cron «61 * * * *» no válida: el campo de minutos admite valores de 0 a 59; 61 está fuera de rango',
  },
  pt: {
    change: "Alterar horário",
    refusal:
      'agendamento de chat inválido: expressão cron «61 * * * *» inválida: o campo dos minutos aceita valores de 0 a 59; 61 está fora do intervalo',
  },
} as const;

async function mockSettings(page: Page) {
  await page.route("**/api/admin/settings", (route: Route) => route.fulfill({ json: { settings: SETTINGS } }));
  await page.route("**/api/admin/settings/*", (route: Route) => {
    const key = decodeURIComponent(new URL(route.request().url()).pathname.split("/").pop() ?? "");
    if (route.request().method() !== "PUT" || !REFUSALS[key]) return route.fallback();
    return route.fulfill({ status: 400, contentType: "text/plain; charset=utf-8", body: REFUSALS[key] });
  });
}

async function mockAnalytics(page: Page) {
  await page.route("**/api/orchestrator/**", async (route: Route) => {
    const path = new URL(route.request().url()).pathname.replace("/api/orchestrator", "");
    if (path === "/me") return route.fulfill({ json: { authenticated: true, username: "e2e", role: "admin" } });
    if (path === "/admin/budgets") return route.fulfill({ json: { budgets: [] } });
    return route.fulfill({ json: {} });
  });
}

test.beforeEach(async ({ context }) => {
  await loginViaCookie(context);
});

for (const lang of ["es", "pt"] as const) {
  test(`${lang}: the monthly spend limit's save error is in the page's language`, async ({ page }) => {
    await mockAnalytics(page);
    await mockSettings(page);

    await page.goto(`/analytics?lang=${lang}`);
    await expect(page.locator("html")).toHaveAttribute("lang", lang);
    await page.getByTestId("edit-monthly-soft-limit").click();
    await page.getByTestId("monthly-soft-limit-input").fill("abc");
    await page.getByTestId("save-monthly-soft-limit").click();

    const error = page.getByTestId("monthly-soft-limit-error");
    await expect(error).toHaveText(EXPECTED[lang].limit);
    await expect(error).not.toContainText("invalid");
  });

  test(`${lang}: a setting's validation error on the Features page is in the page's language`, async ({ page }) => {
    await mockSettings(page);

    await page.goto(`/settings/admin/features?lang=${lang}`);
    await expect(page.locator("html")).toHaveAttribute("lang", lang);
    await page.getByTestId("input-approval_timeout_seconds").fill("5");
    await page.getByTestId("save-approval_timeout_seconds").click();

    const error = page.getByTestId("setting-approval_timeout_seconds").getByRole("alert");
    await expect(error).toHaveText(EXPECTED[lang].timeout);
    await expect(error).not.toContainText("out of range");
  });

  test(`${lang}: the server's refusal of an administrator's patrol schedule is in the page's language`, async ({ page, context }) => {
    await loginViaCookie(context, ADMIN);
    await mockAdminChats(page);
    await page.route("**/api/admin/patrols/**", (route: Route) => {
      if (route.request().method() !== "PATCH") return route.fallback();
      return route.fulfill({ status: 400, contentType: "text/plain; charset=utf-8", body: SCHEDULE_REFUSAL });
    });

    await page.goto(`/settings/admin/chats?lang=${lang}&chat=${STUCK_ID}`);
    await expect(page.locator("html")).toHaveAttribute("lang", lang);
    await page.getByTestId("admin-tab-patrols").click();
    await page.getByRole("button", { name: SCHEDULE_EXPECTED[lang].change }).click();
    await page.getByTestId("admin-patrol-cron").fill("61 * * * *");

    const editor = page.getByTestId("admin-patrol-schedule");
    await expect(editor).toContainText(SCHEDULE_EXPECTED[lang].refusal);
    await expect(editor).not.toContainText("out of range");
    await expect(editor).not.toContainText("field");
  });
}
