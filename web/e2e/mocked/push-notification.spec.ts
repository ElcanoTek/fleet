import { test, expect } from "@playwright/test";
import { loginViaCookie } from "./_session";
import { mockChatBoot } from "./_mocks";

// The headless shell the other specs use shows no notifications.
test.use({ channel: "chromium" });

// The service worker of the built app, in a real browser, given a push the way
// the browser's push service delivers one (docs/PUSH-NOTIFICATIONS.md): what
// the person then sees on their screen, in their language.
for (const [locale, title] of [
  ["en-US", "✓ Reply finished: Dell pacing"],
  ["es-ES", "✓ Respuesta terminada: Dell pacing"],
] as const) {
  test.describe(locale, () => {
    test.use({ locale });
    test(`a finished reply shows a notification with the chat's name (${locale})`, async ({ page, context }) => {
      await loginViaCookie(context);
      await context.grantPermissions(["notifications"]);
      await mockChatBoot(page, { conversations: [] });
      await page.goto("/chat");
      const origin = new URL(page.url()).origin;

      const cdp = await context.newCDPSession(page);
      const registered = new Promise<string>((done) => {
        cdp.on("ServiceWorker.workerRegistrationUpdated", ({ registrations }) => {
          const r = registrations.find((x) => x.scopeURL.startsWith(origin) && !x.isDeleted);
          if (r) done(r.registrationId);
        });
      });
      await cdp.send("ServiceWorker.enable");
      await page.evaluate(async () => {
        await navigator.serviceWorker.register("/sw.js");
        const { active } = await navigator.serviceWorker.ready;
        if (active?.state !== "activated") await new Promise((done) => active?.addEventListener("statechange", done, { once: true }));
      });
      await cdp.send("ServiceWorker.deliverPushMessage", {
        origin,
        registrationId: await registered,
        data: JSON.stringify({ title: "✓ Reply finished: Dell pacing", body: "", url: "/chat?c=conv-1" }),
      });
      const shown = () =>
        page.evaluate(async () => (await (await navigator.serviceWorker.ready).getNotifications()).map((n) => n.title));
      await expect.poll(shown).toEqual([title]);
    });
  });
}
