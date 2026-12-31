import { describe, expect, it } from "vitest";
import { decodeText, MAX_TABLE_COLUMNS, MAX_TABLE_ROWS, parseTable } from "./csv";

describe("parseTable", () => {
  it("splits a .tsv at tabs, whatever its headers hold", () => {
    const table = parseTable("Revenue, USD, net\tCost, USD, net\n1200\t900\n", "out/Spend.TSV");
    expect(table.header).toEqual(["Revenue, USD, net", "Cost, USD, net"]);
    expect(table.rows).toEqual([["1200", "900"]]);
  });

  it("reads quoted cells: separators, quotes and line breaks inside them", () => {
    expect(parseTable('a,b\r\n"x, y","say ""hi""\nthere"\r\n', "a.csv")).toEqual({
      header: ["a", "b"],
      rows: [["x, y", 'say "hi"\nthere']],
      totalRows: 1,
      totalColumns: 2,
    });
  });

  it.each([
    ["semicolons", "a;b\n1,5;2\n", [["1,5", "2"]]],
    ["tabs", "a\tb\n1\t2", [["1", "2"]]],
    ["one column", "a\n1\n\n2\n", [["1"], ["2"]]],
    ["old Mac line ends", "a,b\r1,2\r", [["1", "2"]]],
  ])("reads %s", (_, text, rows) => {
    expect(parseTable(text, "a.csv").rows).toEqual(rows);
  });

  it("counts every row and column but keeps only what it draws", () => {
    const wide = Array.from({ length: MAX_TABLE_COLUMNS + 5 }, (_, i) => i).join(",");
    const table = parseTable(Array.from({ length: MAX_TABLE_ROWS + 11 }, () => wide).join("\n"), "a.csv");
    expect(table.totalRows).toBe(MAX_TABLE_ROWS + 10);
    expect(table.rows).toHaveLength(MAX_TABLE_ROWS);
    expect(table.totalColumns).toBe(MAX_TABLE_COLUMNS + 5);
    expect(table.rows[0]).toHaveLength(MAX_TABLE_COLUMNS);
  });

  it("leaves out the last line of a file that was cut", () => {
    expect(parseTable("a,b\n1,2\n3,4", "a.csv", false).rows).toEqual([["1", "2"]]);
  });

  it("an empty file has no table", () => {
    expect(parseTable("", "a.csv")).toEqual({ header: [], rows: [], totalRows: 0, totalColumns: 0 });
  });
});

describe("decodeText", () => {
  it("drops a UTF-8 mark, and falls back to Windows-1252", () => {
    expect(decodeText(new Uint8Array([0xef, 0xbb, 0xbf, 0x61]))).toBe("a");
    expect(decodeText(new Uint8Array([0x63, 0x61, 0x66, 0xe9]))).toBe("café");
  });

  it("a file cut inside a character is still UTF-8", () => {
    const bytes = new TextEncoder().encode("é,é");
    expect(decodeText(bytes.slice(0, bytes.length - 1), false)).toBe("é,");
  });
});
