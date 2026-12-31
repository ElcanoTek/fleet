import { deflateRawSync } from "node:zlib";
import { describe, expect, it, vi } from "vitest";
import { MAX_TABLE_ROWS } from "./csv";
import * as format from "./numberFormat";
import { openWorkbook } from "./xlsx";
import { workbookBytes, type TestSheet } from "./xlsx.testkit";

const open = (...sheets: TestSheet[]) => openWorkbook(workbookBytes({ sheets }));
const first = async (rows: string, over: Partial<TestSheet> = {}, book: Partial<Parameters<typeof workbookBytes>[0]> = {}) => {
  const workbook = await openWorkbook(workbookBytes({ sheets: [{ name: "Data", rows, ...over }], ...book }));
  return workbook.sheets[0].read();
};
const texts = (sheet: Awaited<ReturnType<typeof first>>) => sheet.rows.map((r) => r.cells.map((c) => c?.text ?? ""));

describe("openWorkbook", () => {
  it("reads texts, numbers, true or false, and errors", async () => {
    const sheet = await first(
      `<row r="1"><c r="A1" t="s"><v>0</v></c><c r="B1" t="inlineStr"><is><t>in </t></is></c><c r="C1" t="b"><v>1</v></c><c r="D1" t="e"><v>#N/A</v></c><c r="E1"><v>12.50</v></c><c r="F1" t="str"><f>A1</f><v>Spend</v></c></row>`,
      {},
      { strings: ["<si><r><t>Sp</t></r><r><rPr><b/></rPr><t>end &amp; clicks</t></r><rPh><t>no</t></rPh></si>"] },
    );
    expect(texts(sheet)).toEqual([["Spend & clicks", "in ", "TRUE", "#N/A", "12.5", "Spend"]]);
    expect(sheet).toMatchObject({ columns: ["A", "B", "C", "D", "E", "F"], cut: false, hidden: false, uncalculated: false, drawings: false });
  });

  it("shows a number as its cell does, and says which are numbers and bold", async () => {
    const sheet = await first(`<row r="1"><c r="A1" s="1"><v>0.00126</v></c><c r="B1" s="2"><v>46387</v></c><c r="C1" s="0"><v>46387</v></c></row>`, {}, {
      styles: `<numFmts><numFmt numFmtId="164" formatCode="MMM dd, yyyy"/></numFmts><fonts><font/><font><b/></font></fonts><cellXfs><xf numFmtId="0" fontId="0"/><xf numFmtId="10" fontId="1"/><xf numFmtId="164" fontId="0"/></cellXfs>`,
    });
    expect(sheet.rows[0].cells).toEqual([
      { text: "0.13%", number: true, bold: true },
      { text: "Dec 31, 2026", number: true, bold: false },
      { text: "46387", number: true, bold: false },
    ]);
  });

  it("gives a cell without a style the default one, not its row's or column's", async () => {
    const sheet = await first(`<row r="1" s="1" customFormat="1"><c r="A1"><v>46387</v></c><c r="B1" s="1"><v>46387</v></c></row>`, { cols: `<cols><col min="1" max="1" style="1"/></cols>` }, {
      styles: `<cellXfs><xf numFmtId="0"/><xf numFmtId="4"/></cellXfs>`,
    });
    expect(texts(sheet)).toEqual([["46387", "46,387.00"]]);
  });

  it("keeps Excel's own row numbers and column letters across gaps", async () => {
    const sheet = await first(`<row r="3"><c r="B3"><v>1</v></c></row><row r="7"><c r="B7" s="4"/></row><row r="9"><c r="AB9"><v>2</v></c></row>`);
    expect(sheet.rows.map((r) => r.number)).toEqual([3, 9]);
    expect(sheet.columns).toHaveLength(28);
    expect(sheet.columns.at(-1)).toBe("AB");
    expect(sheet.rows[1].cells[27]?.text).toBe("2");
  });

  it("counts on when cells and rows do not say where they are", async () => {
    expect(texts(await first(`<row><c><v>1</v></c><c><v>2</v></c></row><row><c><v>3</v></c></row>`))).toEqual([["1", "2"], ["3", ""]]);
  });

  it("shows a formula that was never worked out as it is written", async () => {
    const sheet = await first(`<row r="1"><c r="A1"><f>SUM(B1:B9)</f><v></v></c><c r="B1"><f>1+1</f><v>2</v></c></row>`);
    expect(texts(sheet)).toEqual([["=SUM(B1:B9)", "2"]]);
    expect(sheet.uncalculated).toBe(true);
  });

  it("leaves out what the file hides, and says so", async () => {
    const sheet = await first(`<row r="1"><c r="A1"><v>1</v></c><c r="B1"><v>2</v></c><c r="C1"><v>3</v></c></row><row r="2" hidden="1"><c r="A2"><v>4</v></c></row>`, {
      cols: `<cols><col min="2" max="2" hidden="1"/></cols>`,
    });
    expect(sheet).toMatchObject({ columns: ["A", "C"], hidden: true });
    expect(texts(sheet)).toEqual([["1", "3"]]);
    const workbook = await open({ name: "Notes", rows: "", state: "veryHidden" }, { name: "Data", rows: "" });
    expect(workbook.sheets.map((s) => s.name)).toEqual(["Data"]);
    expect(workbook.hiddenSheets).toBe(true);
  });

  it("draws the first rows of a long sheet, and says it is cut only when more follows", async () => {
    const row = (n: number, cell = "<v>1</v>") => `<row r="${n}"><c r="A${n}">${cell}</c></row>`;
    const full = Array.from({ length: MAX_TABLE_ROWS }, (_, i) => row(i + 1)).join("");
    const exact = await first(full + `<row r="1001"><c r="A1001" s="0"/></row>`);
    expect(exact.rows).toHaveLength(MAX_TABLE_ROWS);
    expect(exact.cut).toBe(false);
    const longer = await first(full + row(1001));
    expect(longer.rows).toHaveLength(MAX_TABLE_ROWS);
    expect(longer.cut).toBe(true);
  });

  it("draws the first columns of a wide sheet, and says it is cut", async () => {
    const sheet = await first(`<row r="1"><c r="A1"><v>1</v></c><c r="CV1"><v>2</v></c></row>`);
    expect(sheet.columns).toHaveLength(60);
    expect(sheet.cut).toBe(true);
  });

  it("draws a merged cell once, across the columns that are left of it", async () => {
    const sheet = await first(`<row r="1"><c r="A1"><v>1</v></c><c r="B1"><v>1</v></c><c r="C1"><v>1</v></c><c r="D1"><v>4</v></c></row><row r="2"><c r="A2"><v>1</v></c><c r="D2"><v>5</v></c></row>`, {
      cols: `<cols><col min="2" max="2" hidden="1"/></cols>`,
      after: `<mergeCells count="1"><mergeCell ref="A1:C2"/></mergeCells>`,
    });
    expect(texts(sheet)).toEqual([["1", "", "4"], ["", "", "5"]]);
    expect(sheet.rows[0].cells[0]?.span).toBe(2);
    expect(sheet.hidden).toBe(false);
  });

  it("decodes what a workbook escapes in a text, once", async () => {
    const sheet = await first(
      `<row r="1"><c r="A1" t="inlineStr"><is><t>First_x000D_\nSecond</t></is></c><c r="B1" t="s"><v>0</v></c><c r="C1" t="str"><f>A1</f><v>a_x0009_b</v></c></row>`,
      {},
      { strings: ["<si><t>_x005F_x0041_ my_x_name</t></si>"] },
    );
    expect(texts(sheet)).toEqual([["First\nSecond", "_x0041_ my_x_name", "a\tb"]]);
  });

  it("formats only the cells it draws", async () => {
    const formatted = vi.spyOn(format, "formatNumber");
    const cells = Array.from({ length: 500 }, () => "<c><v>1</v></c>").join("");
    const sheet = await first(`<row>${cells}</row><row hidden="1">${cells}</row>`, { cols: `<cols><col min="1" max="3" hidden="1"/></cols>` });
    expect(sheet).toMatchObject({ cut: true, hidden: true });
    expect(sheet.columns).toHaveLength(60);
    expect(sheet.columns[0]).toBe("D");
    expect(formatted).toHaveBeenCalledTimes(60);
  });

  it("says when a sheet has charts or pictures", async () => {
    expect((await first(`<row r="1"><c r="A1"><v>1</v></c></row>`, { after: `<drawing r:id="rId1"/>` })).drawings).toBe(true);
  });

  it("reads a file whose tags carry a prefix, and parts that are not compressed", async () => {
    const bytes = workbookBytes({ sheets: [{ name: "Data", rows: `<x:row r="1"><x:c r="A1"><x:v>5</x:v></x:c></x:row>` }], prefix: "x:", stored: true });
    expect(texts(await (await openWorkbook(bytes)).sheets[0].read())).toEqual([["5"]]);
  });

  it("refuses what is not a workbook, and one that declares entities", async () => {
    await expect(openWorkbook(new TextEncoder().encode("name,spend\n1,2") as Uint8Array<ArrayBuffer>)).rejects.toThrow();
    await expect(openWorkbook(new Uint8Array(deflateRawSync(Buffer.alloc(4000, 7))))).rejects.toThrow();
    await expect(openWorkbook(workbookBytes({ sheets: [{ name: "Data", rows: "" }] }).slice(0, 900))).rejects.toThrow();
    await expect(first("", { before: `<!DOCTYPE x [<!ENTITY a "aaaa">]>` })).rejects.toThrow(/document type/);
  });
});
