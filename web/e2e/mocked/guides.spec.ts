import { test, expect } from "@playwright/test";
import { loginViaCookie } from "./_session";
import { mockChatBoot } from "./_mocks";

// The user guides, reached the way a user reaches them: from the rail, mid-task,
// without leaving the app. The guides are plain Markdown rendered by a server
// component, so this spec is really asserting three joins — the rail link, the
// route, and that the Markdown on disk actually made it onto the page.

test("a signed-in user can open the guides from the rail and read a guide", async ({
  page,
  context,
}) => {
  await loginViaCookie(context);
  await mockChatBoot(page);

  page.on("framenavigated", (frame) => {
    if (frame === page.mainFrame() && new URL(frame.url()).pathname === "/login") {
      throw new Error("session bounced to /login mid-navigation");
    }
  });

  await page.goto("/chat");
  // The guides live in the account menu, beside Settings.
  await page.getByRole("button", { name: /account menu/i }).click();
  await page.getByTestId("nav-to-help").click();

  // The index: both guides, as cards.
  await expect(page.getByTestId("guide-card-chat")).toBeVisible({ timeout: 15_000 });
  await expect(page.getByTestId("guide-card-operations-center")).toBeVisible();

  // Into the Operations Center guide — the run-state table is the page's
  // reason for existing, so assert the content, not just the heading.
  await page.getByTestId("guide-card-operations-center").click();
  await expect(page.getByRole("heading", { name: "4. Run states" })).toBeVisible({
    timeout: 15_000,
  });
  await expect(page.getByTestId("guide-prose").getByText("DEAD_LETTERED").first()).toBeVisible();

  // The contents rail jumps within the guide.
  await page.getByRole("link", { name: "7. Working conventions" }).click();
  expect(new URL(page.url()).hash).toBe("#7-working-conventions");

  // And the sidebar still crosses back to chat from here: its pen starts one.
  await page.getByTestId("new-chat-button").click();
  await page.waitForURL((url) => url.pathname === "/chat");
});

// A slug outside the GUIDES table must 404 rather than reach the page — the
// guides are read from disk by filename, so "no request-supplied string ever
// becomes a path" is worth holding to rather than trusting.
test("an unknown guide slug 404s", async ({ page, context }) => {
  await loginViaCookie(context);
  await mockChatBoot(page);
  const response = await page.goto("/help/not-a-guide");
  expect(response?.status()).toBe(404);
});

// User guides are canonical English only: every language gets the top note
// recommending asking the assistant directly in Chat, and non-English locales
// additionally explain in their own language that the guide is in English and
// the assistant will translate for them, while isolating the English guide body
// as lang="en" dir="ltr" so RTL languages (ar/he) render cleanly.
test("guides show the chat-first note in every language and localize/isolate non-English and RTL locales", async ({
  page,
  context,
}) => {
  await loginViaCookie(context);
  await mockChatBoot(page);

  await page.goto("/help/chat?lang=en");
  await expect(page.getByTestId("guide-prose")).toBeVisible({ timeout: 15_000 });
  const enTip = page.getByTestId("guide-chat-tip");
  await expect(enTip).toBeVisible();
  await expect(enTip).not.toHaveAttribute("data-english-notice", "true");
  await expect(enTip.getByRole("link", { name: "Chat" })).toHaveAttribute("href", "/chat");

  await page.goto("/help/chat?lang=es");
  await expect(page.locator("html")).toHaveAttribute("lang", "es");
  const esTip = page.getByTestId("guide-chat-tip");
  await expect(esTip).toBeVisible({ timeout: 15_000 });
  await expect(esTip).toHaveAttribute("data-english-notice", "true");
  await expect(esTip).toContainText("inglés");
  await expect(esTip.getByRole("link", { name: "Chat" })).toHaveAttribute("href", "/chat");

  await page.goto("/help/chat?lang=ar");
  await expect(page.locator("html")).toHaveAttribute("lang", "ar");
  await expect(page.locator("html")).toHaveAttribute("dir", "rtl");
  const arTip = page.getByTestId("guide-chat-tip");
  await expect(arTip).toBeVisible({ timeout: 15_000 });
  await expect(arTip).toHaveAttribute("data-english-notice", "true");
  const prose = page.getByTestId("guide-prose");
  await expect(prose).toHaveAttribute("lang", "en");
  await expect(prose).toHaveAttribute("dir", "ltr");
});
