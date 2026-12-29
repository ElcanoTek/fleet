import { test, expect } from "@playwright/test";
import type { Route } from "@playwright/test";
import { mockChatBoot } from "./_mocks";
import { loginViaCookie } from "./_session";

// Settings → Branding's footer (demo mode): Reset and Save stay on one line,
// inside the page, with the hint naming a bad color beside or above them, on
// phones and desktops and in every language.

const LANGUAGES = ["en", "es", "pt", "de", "fr", "it", "hi", "bn", "uk", "zh", "ja", "ko", "ru", "ar", "he", "pl", "nl", "tr"];

const FIELDS = {
  app_name: "", login_title: "", login_tagline: "", spinner_style: "",
  primary_color: "", accent_color: "", light_bg: "", dark_bg: "",
};

for (const lang of LANGUAGES) {
  test(`the footer keeps its buttons together (${lang})`, async ({ page, context }) => {
    await loginViaCookie(context);
    await page.route("**/api/**", (r: Route) => r.fulfill({ json: {} }));
    await mockChatBoot(page);
    await page.route("**/api/client-config", (r: Route) => r.fulfill({ json: { demo_mode: true } }));
    await page.route("**/api/demo-branding", (r: Route) =>
      r.fulfill({ json: { enabled: true, overrides: FIELDS, defaults: FIELDS, has_logo: false, logo_url: "", revision: 0 } }),
    );
    await page.goto(`/settings/branding?lang=${lang}`);
    const colors = page.locator('input[maxlength="7"]');
    await expect(colors).toHaveCount(4, { timeout: 15_000 });
    for (let i = 0; i < 4; i++) await colors.nth(i).fill("#12");

    const save = page.locator("main button[aria-describedby]").last();
    const hint = page.locator(`[id="${await save.getAttribute("aria-describedby")}"]`);
    const reset = save.locator("xpath=preceding-sibling::button");
    for (const width of [1440, 768, 390, 320]) {
      await page.setViewportSize({ width, height: 800 });
      await save.scrollIntoViewIfNeeded();
      await expect(hint).toBeVisible();
      // All three boxes in one read: the page is still moving after the resize,
      // and one call per box could land on either side of a shift.
      const [s, r, h] = await save.evaluate((button) =>
        [button, button.previousElementSibling!, document.getElementById(button.getAttribute("aria-describedby")!)!].map((el) => {
          const { x, y, width, height } = el.getBoundingClientRect();
          return { x, y, width, height };
        }),
      );
      expect(Math.abs(s.y + s.height / 2 - (r.y + r.height / 2)), `${width}: one line`).toBeLessThan(1);
      for (const [name, box] of Object.entries({ save: s, reset: r, hint: h })) {
        expect(box.x, `${width}: ${name} starts on screen`).toBeGreaterThanOrEqual(0);
        expect(box.x + box.width, `${width}: ${name} ends on screen`).toBeLessThanOrEqual(width);
      }
    }
    // Armed ("Confirm reset") it fits the narrowest one too.
    await reset.click();
    expect((await reset.boundingBox())!.x, "armed reset starts on screen").toBeGreaterThanOrEqual(0);
  });
}

test("saving holds the draft's fields and leaves the focus on Save", async ({ page, context }) => {
  await loginViaCookie(context);
  await page.route("**/api/**", (r: Route) => r.fulfill({ json: {} }));
  await mockChatBoot(page);
  await page.route("**/api/client-config", (r: Route) => r.fulfill({ json: { demo_mode: true } }));
  const state = { enabled: true, overrides: FIELDS, defaults: FIELDS, has_logo: false, logo_url: "", revision: 0 };
  let release = () => {};
  const held = new Promise<void>((resolve) => { release = resolve; });
  await page.route("**/api/demo-branding", async (r: Route) => {
    if (r.request().method() !== "PUT") return r.fulfill({ json: state });
    await held;
    return r.fulfill({ json: { ...state, revision: 1, overrides: r.request().postDataJSON() } });
  });
  await page.goto("/settings/branding");
  const name = page.getByLabel("App name");
  await name.fill("Globex");
  await page.getByRole("button", { name: "Save branding" }).focus();
  await page.keyboard.press("Enter");
  const saving = page.getByRole("button", { name: "Saving…" });
  await expect(saving).toBeFocused();
  await expect(name).toBeDisabled();
  release();
  await expect(page.getByText("Branding saved.")).toBeVisible();
  await expect(name).toBeEnabled();
  await expect(page.getByRole("button", { name: "Save branding" })).toBeFocused();
});
