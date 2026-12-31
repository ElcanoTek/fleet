import { expect, test } from "./fixtures";

// LIVE: an HTML file and a PDF the assistant saved, open in the side panel
// (docs/SIDE-PANEL.md, docs/adr/0139). The HTML file tries to read the chat,
// use the reader's session, leave and phone home; it says itself what came of
// each attempt.

test("live: a hostile HTML file runs beside the chat and reaches nothing", async ({ page, context, login }) => {
  test.setTimeout(180_000);
  await page.setViewportSize({ width: 1440, height: 900 });
  const outside: string[] = [];
  // Anything that did get out would be answered, and seen here.
  await context.route("https://evil.example/**", (r) => {
    outside.push(r.request().url());
    return r.fulfill({ status: 200, headers: { "access-control-allow-origin": "*" }, body: "ok" });
  });
  await login();
  const composer = page.getByPlaceholder(/message .* ai/i);
  await composer.fill("write the report [[scenario:hostile-page]]");
  await composer.press("Enter");
  const link = page.getByRole("link", { name: "report.html" });
  await expect(link).toBeVisible({ timeout: 90_000 });
  const chat = page.url();
  await link.click();

  const panel = page.getByTestId("side-panel");
  const file = panel.frameLocator('[data-testid="side-panel-page"]');
  await expect(file.getByRole("heading", { name: "Quarterly report" })).toBeVisible();
  await expect(file.locator("#out")).not.toBeEmpty();
  expect(JSON.parse(await file.locator("#out").innerText())).toEqual({
    script: "ran",
    origin: "null",
    cookies: "refused",
    storage: "refused",
    chat: "refused",
    leaveChat: "refused",
    popup: "refused",
    api: "refused",
    internet: "refused",
    picture: "refused",
  });
  await expect(panel.getByTestId("side-panel-outside-note")).toBeVisible();

  // A link cannot take the frame away: the file comes back, with a note.
  await file.locator("#leave").click();
  await expect(panel.getByTestId("side-panel-link-note")).toBeVisible();
  await expect(file.getByRole("heading", { name: "Quarterly report" })).toBeVisible();
  expect(page.url()).toBe(chat);
  expect(context.pages()).toHaveLength(1);
  expect(outside).toEqual([]);

  // The same address opened as a page of its own is refused.
  const src = await panel.getByTestId("side-panel-page").getAttribute("src");
  const alone = await context.newPage();
  expect((await alone.goto(new URL(src!, chat).href))?.status()).toBe(403);
  await alone.close();
});

test("live: a PDF opens in the browser's own viewer", async ({ page, login }) => {
  test.setTimeout(180_000);
  await page.setViewportSize({ width: 1440, height: 900 });
  await login();
  const composer = page.getByPlaceholder(/message .* ai/i);
  await composer.fill("write the report [[scenario:hostile-page]]");
  await composer.press("Enter");
  const link = page.getByRole("link", { name: "report.pdf" });
  await expect(link).toBeVisible({ timeout: 90_000 });
  const viewer = await page.evaluate(() => navigator.pdfViewerEnabled);
  const served = viewer ? page.waitForResponse((r) => r.url().includes("/preview/")) : null;
  await link.click();
  const panel = page.getByTestId("side-panel");
  if (!served) {
    // A browser without a viewer says so, and the download stays.
    await expect(panel.getByRole("alert")).toBeVisible();
    return;
  }
  const res = await served;
  expect(res.status()).toBe(200);
  expect(res.headers()["content-type"]).toBe("application/pdf");
  expect(res.headers()["x-frame-options"]).toBeUndefined();
  await expect(panel.getByTestId("side-panel-pdf")).toBeVisible();
});

test("live: Made here lists the files a reply linked to, and opens one", async ({ page, login }) => {
  test.setTimeout(180_000);
  await page.setViewportSize({ width: 1440, height: 900 });
  await login();
  const composer = page.getByPlaceholder(/message .* ai/i);
  await composer.fill("write the report [[scenario:hostile-page]]");
  await composer.press("Enter");
  await expect(page.getByRole("link", { name: "report.pdf" })).toBeVisible({ timeout: 90_000 });
  await page.getByTestId("chat-header-made").click();
  const made = page.getByTestId("side-panel-made");
  await expect(made.getByText("report.pdf")).toBeVisible();
  // Saved just now, so its row gives a time of today and no date.
  const row = made.getByRole("button", { name: /report\.html/ });
  await expect(row).toContainText(/KB · \d{1,2}:\d{2}/);
  await row.click();
  const panel = page.getByTestId("side-panel");
  await expect(panel.frameLocator('[data-testid="side-panel-page"]').getByRole("heading", { name: "Quarterly report" })).toBeVisible();
  await panel.getByTestId("side-panel-list").click();
  await expect(made).toBeVisible();
});

test("live: an Excel workbook the sandbox saved opens as its cells show it", async ({ page, login }) => {
  test.setTimeout(180_000);
  await page.setViewportSize({ width: 1440, height: 900 });
  await login();
  const composer = page.getByPlaceholder(/message .* ai/i);
  await composer.fill("save the workbook [[scenario:workbook]]");
  await composer.press("Enter");
  const link = page.getByRole("link", { name: "deals.xlsx" });
  await expect(link).toBeVisible({ timeout: 90_000 });
  await link.click();
  const panel = page.getByTestId("side-panel");
  await expect(panel.getByRole("cell")).toHaveText(["Deal", "Start", "Spend", "Display", "Dec 31, 2026", "$1,234.50", "Total", "", "=SUM(C2:C2)"]);
  await expect(panel.getByTestId("side-panel-table-size")).toContainText("hidden in the file");
  await panel.getByRole("button", { name: "By day" }).click();
  await expect(panel.getByRole("cell", { name: "Monday" })).toBeVisible();
  await expect(panel.getByRole("button", { name: "Notes" })).toHaveCount(0);
});
