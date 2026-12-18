import { test, expect } from "@playwright/test";
import type { Locator, Page } from "@playwright/test";
import { loginViaCookie } from "./_session";
import { mockChatBoot } from "./_mocks";

const teamProject = {
  id: "p-team", owner_email: "e2e@example.com", name: "Research",
  team_id: "Platform", instructions: "", mcp_servers: [],
  created_at: 1_700_000_000, updated_at: 1_700_000_500,
};
const personalProject = { ...teamProject, id: "p-private", name: "Drafts", team_id: "" };

async function boot(page: Page) {
  await mockChatBoot(page, { conversations: [
    { id: "c-shared", title: "Shared findings", project_id: teamProject.id, team_visible: true },
  ] });
  await page.route("**/api/conversations/*/queue", (route) => route.fulfill({ json: { messages: [] } }));
  await page.route("**/api/me", (route) => route.fulfill({ json: { team_id: "Platform", email: "e2e@example.com" } }));
  await page.route("**/api/projects", (route) => route.fulfill({ json: { projects: [teamProject, personalProject] } }));
  await page.route("**/api/projects/p-team/conversations", (route) => route.fulfill({ json: { conversations: [] } }));
  await page.route("**/api/projects/p-team/team-conversations", (route) => route.fulfill({ json: { conversations: [] } }));
  await page.route("**/api/projects/p-team/files", (route) => route.fulfill({ json: { files: [], truncated: false } }));
  await page.route("**/api/projects/p-team/memories", (route) => route.fulfill({ json: { memories: [] } }));
  await page.route("**/api/projects/p-team/impact", (route) => route.fulfill({ json: { chats_from_teammates: 2 } }));
  await page.route("**/api/projects/p-team/members", (route) => route.fulfill({ json: { members: ["e2e@example.com", "alex@example.com"] } }));
  await page.goto("/chat");
  await expect(page.getByRole("heading", { name: /what can i help with/i })).toBeVisible();
  const openSidebar = page.getByRole("button", { name: "Open sidebar", exact: true });
  if (await openSidebar.isVisible()) await openSidebar.click();
}

// Real layout is essential: jsdom cannot catch grid blockifying an inline chip
// or leaving a comma/question mark on a separate anonymous grid row. The
// punctuation a sentence puts right after a chip ("…with Platform, so",
// "Stop sharing with Platform?") is measured where it is, after the chip's
// own no-wrap box, and must sit in a no-wrap box with the chip: a browser
// may break after an inline box (WebKit does), which would start a line
// with the "?" alone. `punctuated` is how many chips have some.
async function expectInlineChips(dialog: Locator, count: number, punctuated = 0) {
  const chips = dialog.locator("[data-name-chip]");
  await expect(chips).toHaveCount(count);
  const measurements = await chips.evaluateAll((elements) => elements.map((chip) => {
    const rect = chip.getBoundingClientRect();
    const style = getComputedStyle(chip);
    const wrapper = chip.parentElement!;
    const after = chip.nextSibling?.textContent?.trim() ? chip.nextSibling : wrapper.nextSibling;
    const closing = after?.nodeType === Node.TEXT_NODE ? /^[,.;:!?…)\]»”’]+/u.exec(after.textContent ?? "")?.[0] ?? "" : "";
    let suffixOnSameLine = true;
    let suffixHeld = true;
    if (after && closing) {
      const range = document.createRange();
      range.setStart(after, 0);
      range.setEnd(after, closing.length);
      const suffixRect = range.getBoundingClientRect();
      suffixOnSameLine = suffixRect.top < rect.bottom && suffixRect.bottom > rect.top && Math.abs(suffixRect.left - rect.right) < 5;
      const holder = after.parentElement!;
      suffixHeld = holder.contains(chip) && getComputedStyle(holder).whiteSpace === "nowrap";
    }
    return {
      display: style.display, width: rect.width,
      border: Number.parseFloat(style.borderTopWidth), background: style.backgroundColor,
      nowrap: getComputedStyle(wrapper).whiteSpace,
      closing, suffixOnSameLine, suffixHeld,
      fits: rect.left >= 0 && rect.right <= window.innerWidth,
    };
  }));
  for (const chip of measurements) {
    expect(chip.display).toBe("inline-flex");
    expect(chip.width).toBeLessThan(225);
    expect(chip.border).toBeGreaterThan(0);
    expect(chip.background).not.toBe("rgba(0, 0, 0, 0)");
    expect(chip.nowrap).toBe("nowrap");
    expect(chip.suffixOnSameLine).toBe(true);
    expect(chip.suffixHeld).toBe(true);
    expect(chip.fits).toBe(true);
  }
  expect(measurements.filter((chip) => chip.closing).length).toBe(punctuated);
}

// B32/B35: the move and remove confirmations say it in one sentence, which
// stays a compact paragraph even at phone widths.
async function expectCompactSentence(dialog: Locator) {
  const sentence = dialog.getByTestId("move-chat-confirm-body");
  await expect(sentence).toHaveCSS("display", "block");
  expect((await sentence.boundingBox())!.height).toBeLessThan(190);
}

// B29: the rail's Delete project confirmation lists what is lost, three
// warnings, each one's text drawn inside the dialog at this width (measured
// on the text itself: an item's own box keeps the list's width even when
// its text runs past it).
async function expectWarningList(dialog: Locator) {
  // Measured once the counts have landed: until then the first warning is
  // "Counting the chats in it…", and Delete project waits for them.
  await expect(dialog.getByRole("button", { name: "Delete project", exact: true })).toBeEnabled();
  await expect(dialog.getByRole("listitem")).toHaveCount(3);
  const inside = await dialog.evaluate((panel) => {
    const box = panel.getBoundingClientRect();
    return Array.from(panel.querySelectorAll("li")).map((item) => {
      const range = document.createRange();
      range.selectNodeContents(item);
      const text = range.getBoundingClientRect();
      return text.width > 0 && text.left >= box.left && text.right <= box.right;
    });
  });
  expect(inside).toEqual([true, true, true]);
}

for (const width of [1280, 390]) {
  test.describe(`confirmation copy at ${width}px`, () => {
    // Enter through the same desktop controls; resize the open dialog to
    // isolate responsive confirmation layout from the mobile navigation.
    test.use({ viewport: { width: 1280, height: 900 } });
    test.beforeEach(async ({ context, page }) => {
      await loginViaCookie(context);
      await boot(page);
    });
    for (const action of ["move", "remove", "delete", "transfer", "unshare", "stop-sharing"] as const) {
      test(`${action} keeps identity chips inline with punctuation`, async ({ page }) => {
        let dialog: Locator;
        let chipCount = 2;
        // move: "…shared with [Platform], so"; remove: "…with [Platform], along
        // with…"; stop-sharing: "Stop sharing with [Platform]?".
        let punctuated = 1;
        let cancel = "Cancel";
        if (action === "stop-sharing") {
          // The project home's row pill: Platform → Only you asks first.
          await page.route("**/api/projects/p-team/conversations", (route) => route.fulfill({ json: { conversations: [
            { id: "c-shared", title: "Shared findings", updated_at: 1_700_000_400, team_visible: true },
          ] } }));
          await page.getByRole("button", { name: "Open project Research" }).click();
          const row = page.getByTestId("project-chat-row").filter({ hasText: "Shared findings" });
          await row.getByRole("button", { name: "Who can see this chat: Platform" }).click();
          await page.getByRole("menu", { name: "Who can see this chat" }).getByRole("menuitem", { name: /^Only you/ }).click();
          dialog = page.getByTestId("row-unshare-confirm");
          await expect(dialog).toContainText("Stop sharing with Platform?");
          chipCount = 1;
          cancel = "Keep sharing";
        } else if (action === "move" || action === "remove") {
          await page.getByRole("button", { name: "Project Research (1 chat)", exact: true }).click();
          await page.getByRole("button", { name: "Conversation options for Shared findings" }).click();
          await page.getByRole("menuitem", { name: "Move to project", exact: true }).click();
          await page.getByRole("menuitem", { name: action === "move" ? "Drafts" : "Remove from project", exact: true }).click();
          dialog = page.getByTestId("move-chat-confirm");
          if (action === "remove") chipCount = 1;
        } else {
          await page.getByRole("button", { name: "Project options for Research" }).click();
          if (action === "delete") {
            // B29: counts in a list, no inline identity chips.
            await page.getByRole("menuitem", { name: "Delete project", exact: true }).click();
            dialog = page.getByTestId("rail-delete-project-confirm");
            chipCount = 0;
            punctuated = 0;
          } else {
            await page.getByRole("menuitem", { name: "Project settings…" }).click();
            const settings = page.getByRole("dialog", { name: "Settings for Research" });
            chipCount = 0;
            punctuated = 0;
            if (action === "transfer") {
              // B30: the member picker lives inside settings.
              await settings.getByRole("button", { name: "Transfer…", exact: true }).click();
              await settings.getByRole("radio", { name: /alex@example\.com/ }).click();
              dialog = settings.getByRole("group", { name: "Transfer ownership" });
              await expect(dialog).toContainText("alex@example.com becomes the owner.");
            } else {
              // B28: switching to Only you counts what changes before Save.
              await settings.getByRole("radio", { name: /Only you/ }).click();
              dialog = settings;
              await expect(dialog).toContainText("2 chats from teammates");
            }
          }
        }
        await expect(dialog).toBeVisible();
        await page.setViewportSize({ width, height: 900 });
        await expect(dialog).toHaveCSS("opacity", "1");
        await expectInlineChips(dialog, chipCount, punctuated);
        if (action === "move" || action === "remove") await expectCompactSentence(dialog);
        if (action === "delete") await expectWarningList(dialog);
        await page.screenshot({ path: `/tmp/fleet-confirm-${action}-${width}.png`, animations: "disabled" });
        await dialog.getByRole("button", { name: cancel, exact: true }).click();
        await expect(dialog).toBeHidden();
      });
    }
  });
}

test("project settings can be opened directly from the mobile sidebar", async ({ page, context }) => {
  await page.setViewportSize({ width: 390, height: 900 });
  await loginViaCookie(context);
  await boot(page);
  const sidebar = page.getByRole("complementary", { name: "Primary navigation" });
  // Wait for the drawer's entrance animation before targeting its controls;
  // scrolling a still-offscreen control into view changes the drawer itself.
  await expect.poll(async () => (await sidebar.boundingBox())?.x).toBe(0);
  await page.getByRole("button", { name: "Project options for Research" }).click();
  await page.getByRole("menuitem", { name: "Project settings…" }).click();
  await expect(page.getByRole("dialog", { name: "Settings for Research" })).toBeVisible();
});
