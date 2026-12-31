import { test, expect } from "@playwright/test";
import type { Page, Route } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { loginViaCookie } from "./_session";
import { fulfillRecordedTurn, mockChatBoot } from "./_mocks";
import { workbookBytes } from "../../src/app/chat/ui/sidepanel/xlsx.testkit";

// Mocked e2e for the side panel (docs/SIDE-PANEL.md): an email, a chart, a
// CSV file and a picture, each opened beside the chat from where it is.

const CONV = "conv-side";
const CSV_V1 = 'Partner,Spend,Note\nAcme,1200,"Paid, in full"\nGlobex,850,"A long note that has to wrap inside its own column, because a cell that is cut short would hide the part that matters most to whoever is reading it"\n';
const CSV_V2 = "Partner,Spend,Note\nAcme,1300,New total\n";
const SVG = '<svg xmlns="http://www.w3.org/2000/svg" width="400" height="200"><rect width="400" height="200" fill="#6262a0"/></svg>';

const REPORT = '<!doctype html><html lang="en"><title>Report</title><style>body{font-family:sans-serif;margin:2rem}</style><main><h1>October report</h1><p>Spend was up 12%.</p><img src="chart.png" alt=""></main>';

const text = (ref: string, value: string, style = 0) => `<c r="${ref}" s="${style}" t="inlineStr"><is><t>${value}</t></is></c>`;
// Styles: 0 plain, 1 bold, 2 a date, 3 money, 4 percent, 5 thousands.
const BOOK = workbookBytes({
  styles:
    '<numFmts><numFmt numFmtId="164" formatCode="MMM dd, yyyy"/><numFmt numFmtId="165" formatCode="[$$-en-US]#,##0.00"/></numFmts><fonts><font/><font><b/></font></fonts><cellXfs><xf/><xf fontId="1"/><xf numFmtId="164"/><xf numFmtId="165"/><xf numFmtId="10"/><xf numFmtId="3"/></cellXfs>',
  sheets: [
    {
      name: "Deal summary",
      rows:
        `<row r="1">${text("A1", "Channel summary, December 2026, by deal and start date", 1)}</row><row r="3">${["Deal", "Start", "Impressions", "Spend", "CTR"].map((h, i) => text(`${"ABCDE"[i]}3`, h, 1)).join("")}</row>` +
        Array.from({ length: 40 }, (_, i) => {
          const r = i + 4;
          return `<row r="${r}">${text(`A${r}`, `Display ${i + 1}`)}<c r="B${r}" s="2"><v>${46357 + (i % 31)}</v></c><c r="C${r}" s="5"><v>${41_250 * (i + 1)}</v></c><c r="D${r}" s="3"><v>${188.4 * (i + 1)}</v></c><c r="E${r}" s="4"><v>${0.00086 * ((i % 5) + 1)}</v></c></row>`;
        }).join(""),
      after: '<mergeCells count="1"><mergeCell ref="A1:E1"/></mergeCells>',
    },
    { name: "By day", rows: `<row r="1">${text("A1", "Monday")}<c r="B1"><f>SUM(C1:C9)</f></c></row>` },
    { name: "Notes", rows: "", state: "hidden" },
  ],
});

const SPEND = {
  title: "Spend by week",
  components: [
    {
      type: "chart",
      kind: "line",
      labels: ["W1", "W2", "W3", "W4"],
      unit: "$",
      series: [{ name: "Spend", values: [210, 260, 240, 310] }],
    },
  ],
};

const card = (id: string, spec: unknown) => [
  { role: "assistant", type: "tool_call", content: { id, name: "show_ui", input: JSON.stringify(spec) } },
  { role: "tool", type: "tool_result", content: { id, name: "show_ui", text: `UI_DISPLAYED card_id=${id}: shown.`, is_err: false } },
];
const HISTORY = [
  { role: "user", type: "text", content: { text: "Pull October spend and draft the recap" } },
  ...card("call-spend", SPEND),
  {
    role: "assistant",
    type: "text",
    content: { text: "Here is the file: [spend.csv](spend.csv), the report: [report.html](report.html), the workbook: [deals.xlsx](deals.xlsx), and the deck: [recap.pptx](recap.pptx).\n\n![Spend chart](spend.svg)" },
  },
].map((entry, i) => ({ id: i + 1, ...entry }));

const email = (id: string, subject: string, body: string) => ({
  approval_id: id,
  tool: "mcp_sendgrid_send_email",
  summary: { tool: "mcp_sendgrid_send_email", to: "ops@example.com", subject, content: `<h1>${subject}</h1><p>${body}</p>`, content_type: "text/html" },
});

async function openChat(page: Page, csv: () => string = () => CSV_V1) {
  await mockChatBoot(page, { conversations: [{ id: CONV, title: "October recap" }] });
  await page.route(new RegExp(`/api/conversations/${CONV}(?:\\?|$)`), (r: Route) =>
    r.request().method() !== "GET"
      ? r.fulfill({ json: {} })
      : r.fulfill({
          json: {
            conversation: { id: CONV, title: "October recap", persona: "default", model: "test-model", pinned: false },
            history: HISTORY,
            pending_approvals: [email("ap-1", "October recap, first draft", "Spend was up."), email("ap-2", "October recap", "Spend was up 12%.")],
            resolved_approvals: [],
            pending_memory_proposals: [],
          },
        }),
  );
  await page.route(`**/api/conversations/${CONV}/workspace/**`, (r: Route) =>
    r.request().url().endsWith(".svg")
      ? r.fulfill({ contentType: "image/svg+xml", body: SVG })
      : r.request().url().endsWith(".html")
        ? r.fulfill({ contentType: "text/html", body: REPORT })
        : r.request().url().endsWith(".xlsx")
          ? r.fulfill({ contentType: "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", body: Buffer.from(BOOK) })
          : r.fulfill({ contentType: "text/csv", body: csv() }),
  );
  await page.route(`**/api/conversations/${CONV}/outputs`, (r: Route) =>
    r.fulfill({
      json: {
        outputs: ["spend.csv", "report.html", "recap.pptx"].map((name, i) => ({ path: name, name, size: 48_200 * (i + 1), modified_at: 1_790_000_000 + i * 60, shared: true })),
        total: 3,
        shared_count: 0,
        team_visible: false,
        truncated: false,
      },
    }),
  );
  // What the gateway serves an HTML file as (internal/webui/preview.go).
  await page.route(`**/api/conversations/${CONV}/preview/**`, (r: Route) =>
    r.fulfill({ contentType: "text/html", headers: { "Content-Security-Policy": "sandbox allow-scripts; default-src 'none'; style-src 'unsafe-inline'" }, body: REPORT }),
  );
  await page.goto("/chat");
  await page.locator(`[data-conversation-id="${CONV}"]`).click();
  await page.getByText("Here is the file").waitFor();
}

test.beforeEach(async ({ context, page }) => {
  await loginViaCookie(context);
  await page.setViewportSize({ width: 1440, height: 900 });
});

for (const scheme of ["light", "dark"] as const) {
  test(`an email, a chart, a table and a picture open beside the chat (${scheme})`, async ({ page }, info) => {
    await page.emulateMedia({ colorScheme: scheme });
    await openChat(page);
    const panel = page.getByTestId("side-panel");
    const shot = async (name: string) => {
      if (process.env.SHOTS) await page.screenshot({ path: `${process.env.SHOTS}/${name}-${scheme}.png` });
    };

    // The newest email: its card keeps its buttons and says where it went.
    const newest = page.locator('[data-approval-id="ap-2"]');
    await newest.getByTestId("email-open-beside").click();
    await expect(panel).toHaveAttribute("data-kind", "email");
    await expect(panel.getByRole("heading", { name: "October recap" })).toBeVisible();
    await expect(panel.frameLocator("iframe").getByText("Spend was up 12%.")).toBeVisible();
    await expect(newest.getByTestId("email-in-side-panel")).toBeVisible();
    await expect(newest.getByRole("button", { name: /^Send/ }).first()).toBeVisible();
    await shot("email");
    const axe = await new AxeBuilder({ page }).include('[data-testid="side-panel"]').analyze();
    expect(axe.violations, JSON.stringify(axe.violations, null, 2)).toEqual([]);

    // The older one stays where it was put, and says there is a newer one.
    await page.locator('[data-approval-id="ap-1"]').getByTestId("email-open-beside").click();
    await expect(panel.getByTestId("side-panel-newer")).toBeVisible();
    await panel.getByRole("button", { name: "Show it" }).click();
    await expect(panel.frameLocator("iframe").getByText("Spend was up 12%.")).toBeVisible();

    await page.getByTestId("chart-open-beside").click();
    await expect(panel).toHaveAttribute("data-kind", "chart");
    await expect(panel.getByTestId("genui-card")).toBeVisible();
    await expect(page.getByTestId("chart-in-side-panel")).toBeVisible();
    await shot("chart");

    await page.getByRole("link", { name: "spend.csv" }).click();
    await expect(panel.getByRole("columnheader", { name: "Partner" })).toBeVisible();
    await expect(panel.getByRole("cell", { name: "Paid, in full" })).toBeVisible();
    await expect(panel.getByTestId("side-panel-table-size")).toHaveText("2 rows");
    await expect(panel.getByTestId("side-panel-files-notice")).toBeVisible();
    await shot("table");
    await panel.getByRole("button", { name: "Got it" }).click();
    await expect(panel.getByTestId("side-panel-files-notice")).toHaveCount(0);

    await page.getByTestId("image-open-beside").click();
    await expect(panel.getByRole("img", { name: "spend.svg" })).toBeVisible();
    await shot("picture");

    // An HTML report has parts that are not in the file, and the panel says so.
    await page.getByRole("link", { name: "report.html" }).click();
    await expect(panel.frameLocator("iframe").getByRole("heading", { name: "October report" })).toBeVisible();
    await expect(panel.getByTestId("side-panel-outside-note")).toBeVisible();
    await shot("report");
    const axePage = await new AxeBuilder({ page }).include('[data-testid="side-panel"]').analyze();
    expect(axePage.violations, JSON.stringify(axePage.violations, null, 2)).toEqual([]);
    await page.getByTestId("image-open-beside").click();

    // The list has all of them, from the panel and from the chat's title row.
    await panel.getByTestId("side-panel-list").click();
    await expect(panel.getByRole("heading", { name: "Made in this chat" })).toBeVisible();
    await expect(panel.getByTestId("side-panel-made").getByRole("button")).toHaveCount(5);
    await expect(panel.getByRole("link", { name: /recap\.pptx/ })).toBeVisible();
    await shot("list");
    const axeList = await new AxeBuilder({ page }).include('[data-testid="side-panel"]').include('[data-testid="chat-header-made"]').analyze();
    expect(axeList.violations, JSON.stringify(axeList.violations, null, 2)).toEqual([]);
    await panel.getByRole("button", { name: /spend\.csv/ }).click();
    await expect(panel.getByRole("cell", { name: "Paid, in full" })).toBeVisible();
    await page.getByTestId("chat-header-made").click();
    await expect(panel.getByTestId("side-panel-made")).toBeVisible();
    await page.getByTestId("image-open-beside").click();

    // Full screen is a dialog that Escape leaves, and Close gives the chat back.
    await panel.getByTestId("side-panel-full").click();
    await expect(page.getByRole("dialog", { name: "Side panel" })).toBeVisible();
    await shot("full");
    await page.keyboard.press("Escape");
    await expect(page.getByRole("dialog", { name: "Side panel" })).toHaveCount(0);
    await expect(panel).toBeVisible();
    await panel.getByTestId("side-panel-close").click();
    await expect(panel).toHaveCount(0);
    await expect(page.getByTestId("image-open-beside")).toBeFocused();
    info.annotations.push({ type: "scheme", description: scheme });
  });
}

for (const scheme of ["light", "dark"] as const) {
  test(`an Excel workbook opens beside the chat, a sheet at a time (${scheme})`, async ({ page }) => {
    await page.emulateMedia({ colorScheme: scheme });
    await openChat(page);
    const panel = page.getByTestId("side-panel");
    const shot = async (name: string) => {
      if (process.env.SHOTS) await page.screenshot({ path: `${process.env.SHOTS}/${name}-${scheme}.png` });
    };
    await page.getByRole("link", { name: "deals.xlsx" }).click();
    await expect(panel.getByTestId("side-panel-files-notice")).toContainText("Excel");
    await panel.getByRole("button", { name: "Got it" }).click();
    const row = panel.getByRole("row").filter({ has: page.getByRole("rowheader", { name: "4", exact: true }) });
    await expect(row.getByRole("cell")).toHaveText(["Display 1", "Dec 01, 2026", "41,250", "$188.40", "0.09%"]);
    await expect(panel.getByTestId("side-panel-table-size")).toContainText("42 rows");
    await expect(panel.getByTestId("side-panel-table-size")).toContainText("hidden in the file");
    await shot("workbook");
    const axe = await new AxeBuilder({ page }).include('[data-testid="side-panel"]').analyze();
    expect(axe.violations, JSON.stringify(axe.violations, null, 2)).toEqual([]);

    // The letters and the numbers stay in view, and the keyboard can scroll.
    const sheet = panel.getByTestId("side-panel-sheet");
    await sheet.focus();
    await page.keyboard.press("End");
    await expect.poll(() => sheet.evaluate((el) => el.scrollTop)).toBeGreaterThan(100);
    await expect(panel.getByRole("columnheader", { name: "A", exact: true })).toBeInViewport();
    await shot("workbook-scrolled");

    await panel.getByRole("button", { name: "By day" }).click();
    await expect(panel.getByRole("cell", { name: "=SUM(C1:C9)" })).toBeVisible();
    await expect(panel.getByTestId("side-panel-table-size")).toContainText("shown as written");
    await expect(panel.getByRole("button", { name: "Notes" })).toHaveCount(0);
    await shot("workbook-sheet");
  });
}

test("the divider drags, takes arrow keys and keeps its place", async ({ page }) => {
  await openChat(page);
  await page.getByRole("link", { name: "spend.csv" }).click();
  const panel = page.getByTestId("side-panel");
  const divider = panel.getByTestId("side-panel-resize");
  const width = async () => (await panel.boundingBox())!.width;
  const before = await width();
  const box = (await divider.boundingBox())!;
  await page.mouse.move(box.x + 4, box.y + 200);
  await page.mouse.down();
  await page.mouse.move(box.x - 146, box.y + 200, { steps: 5 });
  await page.mouse.up();
  const dragged = await width();
  expect(dragged).toBeGreaterThan(before + 100);
  await divider.focus();
  await page.keyboard.press("ArrowRight");
  expect(await width()).toBeLessThan(dragged);
  const share = await divider.getAttribute("aria-valuenow");
  await page.reload();
  await page.locator(`[data-conversation-id="${CONV}"]`).click();
  await page.getByRole("link", { name: "spend.csv" }).click();
  await expect(divider).toHaveAttribute("aria-valuenow", share!);
});

test("a message says what is open, and the table follows the file", async ({ page }) => {
  let csv = CSV_V1;
  await openChat(page, () => csv);
  await page.getByRole("link", { name: "spend.csv" }).click();
  const panel = page.getByTestId("side-panel");
  await expect(panel.getByRole("cell", { name: "Paid, in full" })).toBeVisible();
  let sent: Record<string, unknown> = {};
  await page.route("**/api/chat", (r: Route) => {
    sent = r.request().postDataJSON() as Record<string, unknown>;
    csv = CSV_V2;
    return fulfillRecordedTurn(r, "text-answer", CONV);
  });
  await page.getByRole("textbox").first().fill("Fix the Acme total");
  await page.keyboard.press("Enter");
  await expect(panel.getByRole("cell", { name: "New total" })).toBeVisible();
  await expect(panel.getByTestId("side-panel-updated")).toBeVisible();
  expect(sent.open_item).toEqual({ kind: "file", title: "spend.csv", ref: "spend.csv" });
});

test("files the panel cannot show still download, and Download files instead brings that back for all", async ({ page }) => {
  await openChat(page);
  const panel = page.getByTestId("side-panel");
  const saved = async (click: () => Promise<void>) => {
    const [d] = await Promise.all([page.waitForEvent("download"), click()]);
    return d.suggestedFilename();
  };
  expect(await saved(() => page.getByRole("link", { name: "recap.pptx" }).click())).toBe("recap.pptx");
  await expect(panel).toHaveCount(0);
  await page.getByRole("link", { name: "spend.csv" }).click();
  expect(await saved(() => panel.getByRole("link", { name: "Download files instead" }).click())).toBe("spend.csv");
  await expect(panel).toHaveCount(0);
  expect(await saved(() => page.getByRole("link", { name: "spend.csv" }).click())).toBe("spend.csv");
  await expect(panel).toHaveCount(0);
});

test("a phone has no side panel", async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 900 });
  await openChat(page);
  await page.setViewportSize({ width: 390, height: 844 });
  await expect(page.getByTestId("email-open-beside")).toHaveCount(0);
  await expect(page.getByTestId("chart-open-beside")).toHaveCount(0);
});
