import { test, expect, type Page, type Route } from "@playwright/test";
import { loginViaCookie } from "./_session";
import { mockChatBoot } from "./_mocks";

// The composer's Tools picker end to end against a mocked catalog shaped like
// the design's sample data: the wrench badge, the popover (On section,
// category headings, search, needs-setup rows), the account menu, and the
// library modal. Screenshots land in test-results/ for a visual check.

const CATEGORIES = [
  { id: "house", name: "Elcano Tools" },
  { id: "ssps", name: "SSPs" },
  { id: "deal-management", name: "Deal Management" },
  { id: "data-storage", name: "Data & Storage" },
  { id: "misc", name: "Misc Tools" },
];

const SERVERS = [
  { name: "dealsheet", display_name: "Deal Sheet", category: "house", always_on: true, enabled: true,
    description: "Build a branded XLSX deal sheet from a batch of created deals, ready to forward to the trader and the client.",
    tools: [], tool_count: 12 },
  { name: "lens", display_name: "Lens", category: "house", enabled: false,
    description: "Classify websites, apps and CTV apps into ad quality tiers with Lens, then read and download the results.",
    tools: ["lens_classify", "lens_list_runs", "lens_download"], tool_count: 3 },
  { name: "pages", display_name: "Pages", category: "house", enabled: false,
    description: "Build, deploy and publish versioned client dashboards from templates.",
    tools: ["pages_deploy", "pages_publish"], tool_count: 2 },
  { name: "deallib", display_name: "Deal Library", category: "deal-management", enabled: false,
    description: "Search, read and update deals stored in the Manifest Deal Library.",
    tools: ["search_deals", "get_deal", "update_deal"], tool_count: 3 },
  { name: "indexexchange", display_name: "Index Exchange", category: "ssps", enabled: true,
    description: "Create, edit and pause private marketplace deals on Index Exchange.",
    tools: ["ix_create_deal", "ix_update_deal", "ix_clone_deal"], tool_count: 3,
    accounts: ["OMG_USD", "OMG_GBP", "OMG_EUR"] },
  { name: "magnite", display_name: "Magnite", category: "ssps", enabled: false,
    description: "Manage Magnite Streaming and DV+ deals: create, update, pause, and pull delivery reports.",
    tools: ["mg_create_deal", "mg_clone_deal"], tool_count: 2, accounts: ["OMG_EMEA"] },
  { name: "pubmatic", display_name: "PubMatic", category: "ssps", enabled: false,
    description: "Create and manage PubMatic PMP deals and curated packages.",
    tools: ["pm_create_deal"], tool_count: 1 },
  { name: "triplelift", display_name: "TripleLift", category: "ssps", enabled: false, status: "unavailable",
    description: "Native and CTV deal management on TripleLift.", tools: [], tool_count: 0 },
  { name: "fastio", display_name: "Fast.io", category: "data-storage", always_on: true, enabled: true,
    description: "Browse, download, upload and share files in the Fast.io workspace where client reporting lands.",
    tools: [], tool_count: 7 },
  { name: "bigquery", display_name: "BigQuery Reporting", category: "data-storage", enabled: false, status: "needs_setup",
    description: "Query the Elcano reporting warehouse for spend, delivery and win-rate by exchange.",
    tools: ["bq_query", "bq_list_tables"], tool_count: 2 },
  { name: "image_generation", display_name: "Image generation", category: "misc", enabled: false,
    description: "Turn this on, then ask for an image.", tools: [], tool_count: 0 },
];

// Account groups (docs/ACCOUNT-GROUPS.md): the bundle's named sets of
// connector accounts, with the server's verdict on each member.
const ACCOUNT_GROUPS = {
  label: "Clients",
  groups: [
    { id: "omg-emea", name: "OMG EMEA", accounts: [
      { server: "indexexchange", account: "OMG_GBP", status: "ok" },
      { server: "magnite", account: "OMG_EMEA", status: "ok" },
    ] },
    { id: "omg-us", name: "OMG US", accounts: [
      { server: "indexexchange", account: "OMG_USD", status: "ok" },
      { server: "pubmatic", account: "omg_us", status: "account_missing" },
    ] },
  ],
};

async function boot(
  page: Page,
  {
    admin,
    accountGroups = false,
    servers = SERVERS,
    path = "/chat",
  }: { admin: boolean; accountGroups?: boolean; servers?: unknown[]; path?: string },
) {
  await page.route("**/api/**", (route) => route.fulfill({ json: {} }));
  await mockChatBoot(page);
  await page.route("**/api/mcp-servers", (r: Route) =>
    r.fulfill({
      json: {
        servers,
        categories: CATEGORIES,
        ...(accountGroups ? { account_groups: ACCOUNT_GROUPS } : {}),
      },
    }),
  );
  await page.route("**/api/admin/settings", (r: Route) =>
    admin ? r.fulfill({ json: {} }) : r.fulfill({ status: 403, body: "forbidden" }),
  );
  await page.route("**/api/client-config", (r: Route) =>
    r.fulfill({ json: { branding: { app_name: "Elcano" } } }),
  );
  await page.goto(path);
}

test("tools popover: badge, On section, headings, search and account menu", async ({ page, context }) => {
  await page.setViewportSize({ width: 1280, height: 860 });
  await loginViaCookie(context);
  await boot(page, { admin: false });

  const wrench = page.getByRole("button", { name: "Tools", exact: true });
  // Index Exchange + the two always-on connections.
  await expect(wrench).toHaveAttribute("data-tip-top", "Tools, 3 on");
  await wrench.click();
  const popover = page.getByTestId("chat-tools-popover");
  await expect(popover).toBeVisible();
  await expect(popover).toHaveCSS("opacity", "1");
  await expect(page.getByRole("textbox", { name: "Search tools" })).toBeFocused();
  await expect(popover.getByRole("group")).toHaveText([/^On/, /^Elcano Tools/, /^SSPs/, /^Deal Management/, /^Misc Tools/]);
  await expect(popover.getByTestId("chat-tools-row-bigquery")).toHaveCount(0);
  await expect(popover.getByTestId("chat-tools-row-triplelift")).toHaveCount(0);
  await expect(page.getByTestId("mcp-seat-indexexchange")).toHaveText(/Elcano/);
  await page.screenshot({ path: "test-results/tools-popover.png" });

  await page.getByTestId("mcp-seat-indexexchange").click();
  // The account menu opens as a switch list: one click on an account switches
  // to it and closes the menu.
  const seatList = page.getByRole("listbox", { name: "Account for Index Exchange" });
  await expect(seatList).toBeVisible();
  await expect(seatList).toHaveCSS("opacity", "1");
  await page.screenshot({ path: "test-results/tools-seat-menu.png" });
  await page.getByRole("option", { name: /OMG_GBP/ }).click();
  await expect(page.getByTestId("mcp-seat-indexexchange")).toHaveText(/^OMG_GBP$/);
  await expect(seatList).toHaveCount(0);

  // "Use several accounts" turns it into a checklist that stays open
  // (docs/MULTI-ACCOUNT-CHATS.md).
  await page.getByTestId("mcp-seat-indexexchange").click();
  await page.getByRole("switch", { name: "Use several accounts" }).click();
  const checklist = page.getByRole("listbox", { name: "Accounts for Index Exchange" });
  await page.getByRole("option", { name: /Elcano/ }).click();
  await expect(page.getByTestId("mcp-seat-indexexchange")).toHaveText(/Elcano \+1/);
  await expect(checklist).toBeVisible();
  await page.screenshot({ path: "test-results/tools-seat-menu-several.png" });
  await page.getByRole("option", { name: /Elcano/ }).click();
  await expect(page.getByTestId("mcp-seat-indexexchange")).toHaveText(/^OMG_GBP$/);
  await page.keyboard.press("Escape");
  await expect(checklist).toHaveCount(0);
  await expect(popover).toBeVisible();

  const search = page.getByRole("textbox", { name: "Search tools" });
  await search.fill("deal");
  // Deal Sheet and Deal Library tie on a name prefix; the house group wins
  // the tie on category order.
  await expect(popover.getByRole("group").first()).toHaveText(/^Elcano Tools/);
  await expect(popover.getByRole("group").nth(1)).toHaveText(/^Deal Management/);
  await page.screenshot({ path: "test-results/tools-popover-search.png" });

  await search.fill("clone");
  await expect(popover.getByTestId("chat-tools-row-magnite")).toContainText("↳ mg_clone_deal");

  await search.fill("bigquery");
  await expect(popover.getByTestId("chat-tools-row-bigquery")).toContainText("Needs admin setup");

  await search.fill("ssp");
  await expect(popover.getByRole("button", { name: "All 3 on" })).toBeVisible();
  await page.screenshot({ path: "test-results/tools-popover-ssp.png" });

  await search.fill("xyz");
  await expect(popover).toContainText("No tools match ‘xyz’");

  await search.press("Escape");
  await expect(search).toHaveValue("");
  await search.press("Escape");
  await expect(popover).toHaveCount(0);
  await expect(wrench).toBeFocused();
});

test("tools library: counts, filters, detail and admin setup link", async ({ page, context }) => {
  await page.setViewportSize({ width: 1280, height: 860 });
  await loginViaCookie(context);
  await boot(page, { admin: true });

  await page.getByRole("button", { name: "Tools", exact: true }).click();
  await page.getByRole("textbox", { name: "Search tools" }).fill("bigquery");
  await page.getByRole("button", { name: /Set up/ }).click();
  const library = page.getByTestId("chat-tools-library");
  await expect(library).toBeVisible();
  await expect(library).toContainText("3 of 11 on");
  const detail = page.getByTestId("chat-tools-library-detail");
  await expect(detail).toContainText("Needs setup before it can be used.");
  await expect(detail.getByRole("link", { name: /Set up in Settings/ })).toHaveAttribute(
    "href",
    "/settings/connections#connector-bigquery",
  );
  await page.screenshot({ path: "test-results/tools-library-setup.png" });

  await library.getByRole("navigation", { name: "Categories" }).getByRole("button", { name: /SSPs/ }).click();
  await library.getByTestId("chat-tools-library-row-indexexchange").getByRole("button").first().click();
  await expect(detail).toContainText("On for this chat");
  await expect(detail.getByTestId("mcp-seat-indexexchange")).toBeVisible();
  await expect(library.getByTestId("chat-tools-library-bulk")).toContainText("Applies to 3 connections in SSPs");
  await detail.getByRole("button", { name: /Show 3 tools/ }).click();
  await expect(detail).toContainText("ix_clone_deal");
  await page.screenshot({ path: "test-results/tools-library-ssps.png" });

  await page.keyboard.press("Escape");
  await expect(library).toHaveCount(0);
});

test("account group chips set every connector in the group to its accounts", async ({ page, context }) => {
  await page.setViewportSize({ width: 1280, height: 860 });
  await loginViaCookie(context);
  await boot(page, { admin: true, accountGroups: true });
  await page.getByRole("button", { name: "Tools", exact: true }).click();
  const popover = page.getByTestId("chat-tools-popover");
  const chips = popover.getByRole("group", { name: "Clients" });
  await expect(chips).toBeVisible();
  const emea = chips.getByRole("button", { name: "OMG EMEA" });
  const us = chips.getByRole("button", { name: /OMG US/ });
  await expect(emea).toHaveAttribute("aria-pressed", "false");
  // A member that is not set up on this box is flagged, not hidden.
  await expect(us).toHaveAttribute("data-flagged", "true");
  await expect(us).toHaveAttribute("title", /Not set up here: PubMatic \(account omg_us\)/);

  // The first group replaces the default account and turns Magnite on.
  await emea.click();
  await expect(emea).toHaveAttribute("aria-pressed", "true");
  await expect(page.getByTestId("mcp-seat-indexexchange")).toHaveText(/^OMG_GBP$/);
  await expect(page.getByTestId("mcp-seat-magnite")).toHaveText(/^OMG_EMEA$/);
  await expect(popover.getByRole("switch", { name: "Magnite" })).toBeChecked();

  // A second group adds its account on the connector the first one set.
  await us.click();
  await expect(us).toHaveAttribute("aria-pressed", "true");
  await expect(page.getByTestId("mcp-seat-indexexchange")).toHaveText(/OMG_USD \+1/);
  await page.screenshot({ path: "test-results/tools-account-groups.png" });

  // Turning the first one off removes only its accounts; a connector left
  // with none is switched off.
  await emea.click();
  await expect(emea).toHaveAttribute("aria-pressed", "false");
  await expect(page.getByTestId("mcp-seat-indexexchange")).toHaveText(/^OMG_USD$/);
  await expect(popover.getByRole("switch", { name: "Magnite" })).not.toBeChecked();

  // Search filters the chips with the rows.
  await page.getByRole("textbox", { name: "Search tools" }).fill("emea");
  await expect(chips.getByRole("button")).toHaveCount(1);
});

// A new-chat link's ?group= (docs/ACCOUNT-GROUPS.md, "Opening a chat with a
// group"): an intake app's "book in chat" link opens a fresh chat with the
// client's group already switched on, as if its chip had been pressed.
test("a new-chat link with ?group= opens the chat with that group on", async ({ page, context }) => {
  await page.setViewportSize({ width: 1280, height: 860 });
  await loginViaCookie(context);
  await boot(page, {
    admin: false,
    accountGroups: true,
    path: "/chat?draft=Book%20intake%20ELC07451&group=omg-emea",
  });
  await expect(page.locator("textarea").first()).toHaveValue("Book intake ELC07451");
  await expect.poll(() => new URL(page.url()).search).toBe("");
  await page.getByRole("button", { name: "Tools", exact: true }).click();
  const chips = page.getByTestId("chat-tools-popover").getByRole("group", { name: "Clients" });
  await expect(chips.getByRole("button", { name: "OMG EMEA" })).toHaveAttribute("aria-pressed", "true");
  await expect(chips.getByRole("button", { name: /OMG US/ })).toHaveAttribute("aria-pressed", "false");
  await expect(page.getByTestId("mcp-seat-indexexchange")).toHaveText(/^OMG_GBP$/);
  await expect(page.getByTestId("mcp-seat-magnite")).toHaveText(/^OMG_EMEA$/);
  await expect(page.getByTestId("chat-toast")).toHaveCount(0);
});

test("a new-chat link with an unknown ?group= opens the chat normally with a notice", async ({ page, context }) => {
  await page.setViewportSize({ width: 1280, height: 860 });
  await loginViaCookie(context);
  await boot(page, { admin: false, accountGroups: true, path: "/chat?group=%3Cb%3Ex%3C%2Fb%3E" });
  await expect(page.getByTestId("chat-toast")).toContainText("The account group in this link isn't available here");
  await expect.poll(() => new URL(page.url()).search).toBe("");
  await page.getByRole("button", { name: "Tools", exact: true }).click();
  const chips = page.getByTestId("chat-tools-popover").getByRole("group", { name: "Clients" });
  await expect(chips.getByRole("button", { name: "OMG EMEA" })).toHaveAttribute("aria-pressed", "false");
});

test("a bundle with no account groups shows no chip row", async ({ page, context }) => {
  await page.setViewportSize({ width: 1280, height: 860 });
  await loginViaCookie(context);
  await boot(page, { admin: true });
  await page.getByRole("button", { name: "Tools", exact: true }).click();
  await expect(page.getByTestId("chat-tools-popover")).toBeVisible();
  await expect(page.getByTestId("chat-tools-account-groups")).toHaveCount(0);
});

// A connector with many accounts: the menu is never taller than the room it
// opens into. Its list scrolls inside, and the "Use several accounts" switch
// at its foot stays on screen and clickable, at any window height.
for (const height of [860, 620, 480]) {
  test(`account menu with many accounts fits a ${height}px window`, async ({ page, context }) => {
    await page.setViewportSize({ width: 1280, height });
    await loginViaCookie(context);
    const many = SERVERS.map((s) =>
      s.name === "indexexchange"
        ? { ...s, accounts: Array.from({ length: 24 }, (_, i) => `client_account_${i + 1}`) }
        : s,
    );
    await boot(page, { admin: true, servers: many });
    await page.getByRole("button", { name: "Tools", exact: true }).click();
    const popover = page.getByTestId("chat-tools-popover");
    await expect(popover).toBeVisible();
    // Wait out the popover's entrance (it rises into place as it fades in).
    // A click on a target that is still moving is retried, and a retried
    // click first scrolls its target to the list's end. That scroll's event
    // fires a frame later, just after the menu opens, and closes it: a scroll
    // outside the menu closes it, as it should.
    await expect(popover).toHaveCSS("opacity", "1");
    const pill = page.getByTestId("mcp-seat-indexexchange");
    await expect(pill).toHaveText(/Elcano/);
    // Put the row fully in view first and let that scroll pass, for the same
    // reason.
    await pill.evaluate((el) => el.scrollIntoView({ block: "center" }));
    await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));
    // Bringing a row into view scrolls the list, never the popover itself:
    // its search row stays where it is.
    expect(await popover.evaluate((el) => el.scrollTop)).toBe(0);
    await expect(page.getByRole("textbox", { name: "Search tools" })).toBeInViewport({ ratio: 1 });
    const scrolledTo = () =>
      pill.evaluate((el) => (el.closest(".overflow-y-auto") as HTMLElement).scrollTop);
    const before = await scrolledTo();
    await pill.click();

    const menu = page.locator("[data-seat-menu]");
    await expect(menu).toBeVisible();
    await expect(menu).toHaveCSS("opacity", "1");
    // The pointer is on the row now. That does not scroll the list: a scroll
    // outside the menu would have closed it.
    expect(await scrolledTo()).toBe(before);
    expect(await popover.evaluate((el) => el.scrollTop)).toBe(0);
    const box = (await menu.boundingBox())!;
    expect(box.y).toBeGreaterThanOrEqual(0);
    expect(box.y + box.height).toBeLessThanOrEqual(height);

    const several = page.getByRole("switch", { name: "Use several accounts" });
    const switchBox = (await several.boundingBox())!;
    expect(switchBox.y).toBeGreaterThanOrEqual(box.y);
    expect(switchBox.y + switchBox.height).toBeLessThanOrEqual(box.y + box.height);
    await page.screenshot({ path: `test-results/tools-seat-menu-many-${height}.png` });
    // Clickable where it is, and the last account is reachable by scrolling
    // the list, not the page.
    await several.click({ trial: false });
    await expect(several).toBeChecked();
    const last = page.getByRole("option", { name: "client_account_24" });
    await last.scrollIntoViewIfNeeded();
    await last.click();
    await expect(page.getByTestId("mcp-seat-indexexchange")).toHaveText(/Elcano \+1/);
    const after = (await menu.boundingBox())!;
    expect(after.y + after.height).toBeLessThanOrEqual(height);
    // The switch is never locked: off goes back to the first account.
    await several.click();
    await expect(several).not.toBeChecked();
    await expect(page.getByTestId("mcp-seat-indexexchange")).toHaveText(/^Elcano$/);
  });
}

// The library's detail pane has the same menu, in a dialog: it fits the
// window there too and its switch works.
test("account menu in the library fits the window and its switch works", async ({ page, context }) => {
  await page.setViewportSize({ width: 1280, height: 640 });
  await loginViaCookie(context);
  const many = SERVERS.map((s) =>
    s.name === "indexexchange"
      ? { ...s, accounts: Array.from({ length: 24 }, (_, i) => `client_account_${i + 1}`) }
      : s,
  );
  await boot(page, { admin: true, servers: many });
  await page.getByRole("button", { name: "Tools", exact: true }).click();
  await page.getByRole("button", { name: "Open tool library" }).click();
  const library = page.getByTestId("chat-tools-library");
  await expect(library).toBeVisible();
  await library.getByTestId("chat-tools-library-row-indexexchange").getByRole("button").first().click();
  const field = page.getByTestId("chat-tools-library-detail").getByTestId("mcp-seat-indexexchange");
  await field.click();
  const menu = page.locator("[data-seat-menu]");
  await expect(menu).toBeVisible();
  const box = (await menu.boundingBox())!;
  expect(box.y).toBeGreaterThanOrEqual(0);
  expect(box.y + box.height).toBeLessThanOrEqual(640);
  const several = page.getByRole("switch", { name: "Use several accounts" });
  await several.click();
  await expect(several).toBeChecked();
  await page.getByRole("option", { name: "client_account_2", exact: true }).click();
  await expect(field).toHaveText(/Elcano \+1/);
  await several.click();
  await expect(several).not.toBeChecked();
  await expect(field).toHaveText(/Elcano/);
  await expect(field).not.toHaveText(/\+1/);
  await page.screenshot({ path: "test-results/tools-library-seat-menu.png" });
});

test("tools picker renders in the dark theme", async ({ page, context }) => {
  await page.setViewportSize({ width: 1280, height: 860 });
  await page.emulateMedia({ colorScheme: "dark" });
  await loginViaCookie(context);
  await boot(page, { admin: true });
  await page.getByRole("button", { name: "Tools", exact: true }).click();
  await expect(page.getByTestId("chat-tools-popover")).toHaveCSS("opacity", "1");
  await page.screenshot({ path: "test-results/tools-popover-dark.png" });
  await page.getByRole("textbox", { name: "Search tools" }).fill("bigquery");
  await page.getByRole("button", { name: /Set up/ }).click();
  await expect(page.getByTestId("chat-tools-library")).toBeVisible();
  await page.screenshot({ path: "test-results/tools-library-dark.png" });
});

test("tools picker fits a phone without sideways scroll", async ({ page, context }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await loginViaCookie(context);
  await boot(page, { admin: false });
  await page.getByRole("button", { name: "Tools", exact: true }).click();
  const popover = page.getByTestId("chat-tools-popover");
  await expect(popover).toHaveCSS("opacity", "1");
  const box = await popover.boundingBox();
  expect(box && box.x >= 0 && box.x + box.width <= 390).toBe(true);
  await page.screenshot({ path: "test-results/tools-popover-phone.png" });
  await page.getByRole("button", { name: "Open library" }).click();
  const library = page.getByTestId("chat-tools-library");
  await expect(library).toBeVisible();
  expect(await library.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
  await page.screenshot({ path: "test-results/tools-library-phone.png" });
});

test.describe("on a touch phone", () => {
  test.use({ hasTouch: true, isMobile: true });

  test("tablet rail filters keep 44px touch targets", async ({ page, context }) => {
    await page.setViewportSize({ width: 820, height: 1180 });
    await loginViaCookie(context);
    await boot(page, { admin: true });
    await page.getByRole("button", { name: "Tools", exact: true }).tap();
    await page.getByRole("button", { name: "Open library" }).tap();
    const rail = page.getByTestId("chat-tools-library").getByRole("navigation", { name: "Status" });
    const heights = await rail.getByRole("button").evaluateAll((b) => b.map((n) => n.getBoundingClientRect().height));
    expect(Math.min(...heights)).toBeGreaterThanOrEqual(44);
  });

  test("library: close top-right, detail is its own view, no keyboard on open", async ({ page, context }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await loginViaCookie(context);
    await boot(page, { admin: true });
    await page.getByRole("button", { name: "Tools", exact: true }).tap();
    const popover = page.getByTestId("chat-tools-popover");
    await expect(popover).toHaveCSS("opacity", "1");
    // Focusing the search field would open the keyboard over the list.
    await expect(page.getByRole("textbox", { name: "Search tools" })).not.toBeFocused();
    // The bulk strip is 44px tall, so All on / All off stay out of the search row.
    const strip = (await page.getByTestId("chat-mcp-all-actions").boundingBox())!;
    expect(strip.height).toBeGreaterThanOrEqual(44);
    // The footer is tall enough that "Open library"'s 44px touch box is not clipped.
    const footerLink = (await page.getByRole("button", { name: "Open library" }).boundingBox())!;
    const pop = (await popover.boundingBox())!;
    expect(pop.y + pop.height - (footerLink.y + footerLink.height / 2)).toBeGreaterThanOrEqual(22);
    await page.getByRole("button", { name: "Open library" }).tap();

    const library = page.getByTestId("chat-tools-library");
    await expect(library).toBeVisible();
    await expect(library.getByLabel("Search tools")).not.toBeFocused();
    await expect(library.getByLabel("Search tools")).toBeVisible();
    // A hardware keyboard's Shift+Tab from the focused sheet stays inside it.
    await page.keyboard.press("Shift+Tab");
    expect(await library.evaluate((el) => el.contains(document.activeElement))).toBe(true);
    // Rows are at least 44px tall, so neighbouring switches' touch boxes never overlap.
    const heights = await library
      .locator('[data-testid^="chat-tools-library-row-"]')
      .evaluateAll((rows) => rows.map((r) => r.getBoundingClientRect().height));
    expect(Math.min(...heights)).toBeGreaterThanOrEqual(44);
    // The row's tap target is its full height, and the filter chips are 44px.
    const tapHeights = await library
      .locator('[data-testid^="chat-tools-library-row-"] > button')
      .evaluateAll((btns) => btns.map((b) => b.getBoundingClientRect().height));
    expect(Math.min(...tapHeights)).toBeGreaterThanOrEqual(44);
    const chip = (await library.getByRole("navigation", { name: "Categories" }).getByRole("button").first().boundingBox())!;
    expect(chip.height).toBeGreaterThanOrEqual(44);
    // The close button stays in the top-right corner when the admin link wraps.
    const close = (await page.getByRole("button", { name: "Close tools library" }).boundingBox())!;
    expect(390 - (close.x + close.width)).toBeLessThan(24);
    expect(close.y).toBeLessThan(24);

    // Tapping a row opens its detail in place of the list, with a way back.
    await library.getByTestId("chat-tools-library-row-magnite").getByRole("button").first().tap();
    const detail = page.getByTestId("chat-tools-library-detail");
    await expect(detail).toBeInViewport();
    await expect(library.getByRole("region", { name: "Connections" })).toBeHidden();
    await page.screenshot({ path: "test-results/tools-library-phone-detail.png" });
    await page.getByRole("button", { name: "All connections" }).tap();
    await expect(library.getByTestId("chat-tools-library-row-magnite")).toBeInViewport();

    // Escape steps back from the detail before it closes the library.
    await library.getByTestId("chat-tools-library-row-indexexchange").getByRole("button").first().tap();
    await page.keyboard.press("Escape");
    await expect(library.getByRole("region", { name: "Connections" })).toBeVisible();
    await expect(library).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(library).toHaveCount(0);
  });

  test("account menu options are 44px touch targets", async ({ page, context }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await loginViaCookie(context);
    await boot(page, { admin: true });
    await page.getByRole("button", { name: "Tools", exact: true }).tap();
    await expect(page.getByTestId("chat-tools-popover")).toHaveCSS("opacity", "1");
    // The menu closes on any scroll outside it. tap() first scrolls the pill
    // into view, and that scroll's event can fire a frame later, just after the
    // menu opens. Scroll first and let the event pass, then tap.
    const seat = page.getByTestId("mcp-seat-indexexchange");
    await seat.scrollIntoViewIfNeeded();
    await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))));
    await seat.tap();
    const list = page.getByRole("listbox", { name: "Account for Index Exchange" });
    await expect(list).toBeVisible();
    const heights = await list.getByRole("option").evaluateAll((o) => o.map((n) => n.getBoundingClientRect().height));
    expect(heights.length).toBeGreaterThan(1);
    expect(Math.min(...heights)).toBeGreaterThanOrEqual(44);
  });

  test("a hardware keyboard on a touch device still lands in search", async ({ page, context }) => {
    await page.setViewportSize({ width: 820, height: 1180 });
    await loginViaCookie(context);
    await boot(page, { admin: true });
    await page.getByRole("button", { name: "Tools", exact: true }).focus();
    await page.keyboard.press("Enter");
    await expect(page.getByRole("textbox", { name: "Search tools" })).toBeFocused();
  });

  test("switching a connector out of the status filter keeps its detail open", async ({ page, context }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await loginViaCookie(context);
    await boot(page, { admin: true });
    await page.getByRole("button", { name: "Tools", exact: true }).tap();
    await page.getByRole("button", { name: "Open library" }).tap();
    const library = page.getByTestId("chat-tools-library");
    await library.getByRole("navigation", { name: "Status" }).getByRole("button", { name: /^On/ }).tap();
    await library.getByTestId("chat-tools-library-row-indexexchange").locator("> button").tap();
    const detail = page.getByTestId("chat-tools-library-detail");
    await expect(detail).toContainText("Index Exchange");
    await detail.getByRole("switch", { name: "Index Exchange" }).tap();
    await expect(detail).toContainText("Index Exchange");
    await expect(detail).toContainText("Off for this chat");
  });
});

test("narrow window: opening a connector from the menu focuses the detail's back button", async ({ page, context }) => {
  await page.setViewportSize({ width: 600, height: 800 });
  await loginViaCookie(context);
  await boot(page, { admin: true });
  await page.getByRole("button", { name: "Tools", exact: true }).click();
  await page.getByRole("textbox", { name: "Search tools" }).fill("bigquery");
  await page.getByRole("button", { name: /Set up/ }).click();
  const library = page.getByTestId("chat-tools-library");
  await expect(library.getByTestId("chat-tools-library-detail")).toBeInViewport();
  await expect(page.getByRole("button", { name: "All connections" })).toBeFocused();
});

test("tablet: a rail filter beside an open detail returns to the filtered list", async ({ page, context }) => {
  await page.setViewportSize({ width: 820, height: 1180 });
  await loginViaCookie(context);
  await boot(page, { admin: true });
  await page.getByRole("button", { name: "Tools", exact: true }).click();
  await page.getByRole("button", { name: "Open library" }).click();
  const library = page.getByTestId("chat-tools-library");
  await library.getByTestId("chat-tools-library-row-magnite").getByRole("button").first().click();
  await expect(library.getByRole("region", { name: "Connections" })).toBeHidden();
  // Magnite is off, so "On" filters it out: the list comes back, filtered.
  await library.getByRole("navigation", { name: "Status" }).getByRole("button", { name: /^On/ }).click();
  await expect(library.getByRole("region", { name: "Connections" })).toBeVisible();
  await expect(library.getByTestId("chat-tools-library-row-magnite")).toHaveCount(0);
  await expect(library.getByTestId("chat-tools-library-row-indexexchange")).toBeVisible();
  // A search from the rail does the same, even one that matches nothing.
  await library.getByTestId("chat-tools-library-row-indexexchange").getByRole("button").first().click();
  await expect(library.getByRole("region", { name: "Connections" })).toBeHidden();
  await library.getByLabel("Search tools").fill("zzz");
  await expect(library.getByRole("region", { name: "Connections" })).toBeVisible();
  await expect(library).toContainText("No tools match ‘zzz’");
});

test("short window: the popover fits below the chat header instead of being clipped", async ({ page, context }) => {
  await page.setViewportSize({ width: 1280, height: 500 });
  await loginViaCookie(context);
  await boot(page, { admin: true });
  await page.getByRole("button", { name: "Tools", exact: true }).click();
  const popover = page.getByTestId("chat-tools-popover");
  await expect(popover).toHaveCSS("opacity", "1");
  // The chat column clips its overflow and starts below the header, so the
  // popover's top edge (and its search row) must stay inside it.
  const { top, clipTop } = await popover.evaluate((el) => {
    let clip = 0;
    for (let a = el.parentElement; a; a = a.parentElement) {
      if (getComputedStyle(a).overflowY !== "visible") {
        clip = a.getBoundingClientRect().top;
        break;
      }
    }
    return { top: el.getBoundingClientRect().top, clipTop: clip };
  });
  expect(clipTop).toBeGreaterThan(0);
  expect(top).toBeGreaterThanOrEqual(clipTop);
  await expect(page.getByRole("textbox", { name: "Search tools" })).toBeInViewport({ ratio: 1 });
});
