// Reads an Excel workbook for the side panel (docs/SIDE-PANEL.md): a ZIP of XML
// parts. Values and how their cells show them, nothing else: no formula is
// worked out, no macro or link is followed, and what a part may unpack to is
// bounded, because the file is the assistant's or a stranger's.
import { MAX_TABLE_COLUMNS, MAX_TABLE_ROWS } from "./csv";
import { BUILTIN_FORMATS, formatNumber } from "./numberFormat";
import { readUpTo } from "./useWorkspaceFile";

/** The most of one part that is unpacked. */
export const MAX_PART_BYTES = 48 * 1024 * 1024;

/** span: how many of the drawn columns the cell is merged across. */
export type SheetCell = { text: string; number: boolean; bold: boolean; span?: number };
export type Sheet = {
  /** The letters of the columns drawn. */
  columns: string[];
  /** Rows that hold something, under the number Excel gives them. */
  rows: { number: number; cells: (SheetCell | undefined)[] }[];
  /** There is more than is drawn. */
  cut: boolean;
  /** Rows or columns are hidden in the file, and left out here. */
  hidden: boolean;
  /** A formula has no saved result: Excel works it out when it opens the file. */
  uncalculated: boolean;
  /** Charts or pictures lie on the sheet. */
  drawings: boolean;
};
export type Workbook = { sheets: { name: string; read: () => Promise<Sheet> }[]; hiddenSheets: boolean };

/** Columns an Excel sheet has. */
const SHEET_COLUMNS = 16_384;

type Part = { method: number; size: number; at: number };

/** The archive's directory, by part name. */
function directory(bytes: Uint8Array): Map<string, Part> {
  const view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
  let end = bytes.length - 22;
  const first = Math.max(0, end - 0xffff);
  while (end >= first && view.getUint32(end, true) !== 0x06054b50) end--;
  if (end < first) throw new Error("not a workbook");
  const parts = new Map<string, Part>();
  let at = view.getUint32(end + 16, true);
  for (let left = view.getUint16(end + 10, true); left > 0; left--) {
    if (view.getUint32(at, true) !== 0x02014b50) throw new Error("damaged workbook");
    const nameSize = view.getUint16(at + 28, true);
    const name = new TextDecoder().decode(bytes.subarray(at + 46, at + 46 + nameSize));
    parts.set(name.toLowerCase(), {
      method: view.getUint16(at + 10, true),
      size: view.getUint32(at + 20, true),
      at: view.getUint32(at + 42, true),
    });
    at += 46 + nameSize + view.getUint16(at + 30, true) + view.getUint16(at + 32, true);
  }
  return parts;
}

async function unpack(bytes: Uint8Array<ArrayBuffer>, part: Part): Promise<{ text: string; complete: boolean }> {
  const view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
  if (view.getUint32(part.at, true) !== 0x04034b50) throw new Error("damaged workbook");
  const from = part.at + 30 + view.getUint16(part.at + 26, true) + view.getUint16(part.at + 28, true);
  const packed = new Response(bytes.slice(from, from + part.size));
  if (part.method !== 0 && part.method !== 8) throw new Error("unknown compression");
  const unpacked = part.method === 0 ? packed.body : packed.body?.pipeThrough(new DecompressionStream("deflate-raw"));
  const read = await readUpTo(new Response(unpacked), MAX_PART_BYTES);
  return { text: new TextDecoder().decode(read.bytes), complete: read.complete };
}

function parseXml(text: string): Element {
  // Office writes none, and one could define entities that grow without end.
  if (/<!DOCTYPE/i.test(text)) throw new Error("unexpected document type");
  const doc = new DOMParser().parseFromString(text, "application/xml");
  if (doc.getElementsByTagName("parsererror").length > 0) throw new Error("damaged workbook");
  return doc.documentElement;
}

const children = (el: Element | undefined, name: string) => (el ? [...el.children].filter((c) => c.localName === name) : []);
const child = (el: Element | undefined, name: string) => children(el, name)[0];
const isOn = (value: string | null) => value === "1" || value === "true";
/** An attribute of the relationships namespace, whatever prefix the file gives it. */
const relationId = (el: Element) => [...el.attributes].find((a) => a.localName === "id" && a.name !== "id")?.value ?? "";

/** Text as a workbook writes it: _x000D_ is a carriage return, _x005F_ an underscore. */
function decoded(text: string): string {
  return text
    .replace(/_x([0-9a-f]{4})_/gi, (_, code: string) => String.fromCharCode(parseInt(code, 16)))
    .replace(/\r\n?/g, "\n");
}

/** The text of a string item: its runs, without the reading aids beside them. */
function stringText(item: Element | undefined): string {
  if (!item) return "";
  return [...item.children]
    .flatMap((c) => (c.localName === "t" ? [c] : c.localName === "r" ? children(c, "t") : []))
    .map((t) => decoded(t.textContent))
    .join("");
}

type Style = { code?: string; bold: boolean };

function readStyles(root: Element | undefined): Style[] {
  const codes = new Map(
    children(child(root, "numFmts"), "numFmt").map((f) => [Number(f.getAttribute("numFmtId")), f.getAttribute("formatCode") ?? ""]),
  );
  const bold = children(child(root, "fonts"), "font").map((f) => {
    const b = child(f, "b");
    return b !== undefined && (b.getAttribute("val") === null || isOn(b.getAttribute("val")));
  });
  return children(child(root, "cellXfs"), "xf").map((xf) => {
    const id = Number(xf.getAttribute("numFmtId"));
    return { code: codes.get(id) ?? BUILTIN_FORMATS[id], bold: bold[Number(xf.getAttribute("fontId"))] ?? false };
  });
}

/** "AB12" → 27: the column, counted from 0. */
function columnIndex(ref: string): number {
  let n = 0;
  for (const ch of ref) {
    const letter = ch.charCodeAt(0) - 64;
    if (letter < 1 || letter > 26) break;
    n = n * 26 + letter;
  }
  return n - 1;
}

function columnLetters(index: number): string {
  let s = "";
  for (let n = index + 1; n > 0; n = Math.floor((n - 1) / 26)) s = String.fromCharCode(65 + ((n - 1) % 26)) + s;
  return s;
}

/**
 * The sheet's XML up to the end of the last row that is drawn, closed so that
 * it still parses: a sheet can hold a million rows.
 */
function firstRows(text: string, complete: boolean): { xml: string; cut: boolean } {
  const prefix = /<([\w.-]+:)?worksheet[\s>]/.exec(text)?.[1] ?? "";
  const close = `</${prefix}row>`;
  let end = 0;
  for (let rows = 0; rows < MAX_TABLE_ROWS; rows++) {
    const next = text.indexOf(close, end);
    if (next < 0) {
      if (complete) return { xml: text, cut: false };
      break;
    }
    end = next + close.length;
  }
  if (end === 0) throw new Error("no whole row");
  // Rows that only carry a style are not more of the file.
  const more = !complete || new RegExp(`<${prefix}(?:v|f|is)[\\s>]`).test(text.slice(end));
  return { xml: `${text.slice(0, end)}</${prefix}sheetData></${prefix}worksheet>`, cut: more };
}

type Area = { left: number; top: number; right: number; bottom: number };

/** The sheet's merged cells, which come after its rows. */
function mergedAreas(text: string): Area[] {
  return [...text.slice(text.lastIndexOf("sheetData>")).matchAll(/<(?:[\w.-]+:)?mergeCell\s[^>]*?ref="([A-Z]+)(\d+):([A-Z]+)(\d+)"/g)].map((m) => ({
    left: columnIndex(m[1]),
    top: Number(m[2]),
    right: columnIndex(m[3]),
    bottom: Number(m[4]),
  }));
}

function readSheet(part: { text: string; complete: boolean }, strings: string[], styles: Style[], date1904: boolean): Sheet {
  const { xml, cut } = firstRows(part.text, part.complete);
  const root = parseXml(xml);
  const hiddenColumns = children(child(root, "cols"), "col")
    .filter((c) => isOn(c.getAttribute("hidden")))
    .map((c) => [Number(c.getAttribute("min")) - 1, Number(c.getAttribute("max")) - 1]);
  const isHidden = (column: number) => hiddenColumns.some(([from, to]) => column >= from && column <= to);
  // The columns drawn are known before any cell is formatted: a wide sheet has
  // a million cells and shows sixty thousand.
  const drawable: number[] = [];
  for (let i = 0; i < SHEET_COLUMNS && drawable.length < MAX_TABLE_COLUMNS; i++) if (!isHidden(i)) drawable.push(i);
  const lastDrawable = drawable[drawable.length - 1] ?? -1;
  const merged = part.complete ? mergedAreas(part.text) : [];
  const read: { number: number; cells: Map<number, SheetCell>; areas: Area[] }[] = [];
  let hidden = false;
  let uncalculated = false;
  let last = -1;
  let rowNumber = 0;
  for (const row of children(child(root, "sheetData"), "row")) {
    rowNumber = Number(row.getAttribute("r")) || rowNumber + 1;
    const rowHidden = isOn(row.getAttribute("hidden"));
    const cells = new Map<number, SheetCell>();
    const areas = merged.filter((a) => a.top <= rowNumber && rowNumber <= a.bottom);
    let column = -1;
    for (const c of children(row, "c")) {
      const ref = c.getAttribute("r");
      column = ref ? columnIndex(ref) : column + 1;
      // No s is style 0, the schema's default: a row's or column's own style is
      // for the cells the file does not have. Whoever writes a cell copies it.
      const style = styles[Number(c.getAttribute("s") ?? 0)];
      const skipped = rowHidden || column > lastDrawable || isHidden(column);
      const type = c.getAttribute("t") ?? "n";
      const value = child(c, "v")?.textContent ?? "";
      const formula = child(c, "f");
      let text = value;
      let number = false;
      if (type === "inlineStr") text = stringText(child(c, "is"));
      else if (formula && value === "" && type !== "str") {
        text = `=${formula.textContent || "…"}`;
        if (!skipped) uncalculated = true;
      } else if (type === "s") text = strings[Number(value)] ?? "";
      else if (type === "str") text = decoded(value);
      else if (type === "b") text = value === "1" ? "TRUE" : "FALSE";
      else if (type === "n" && value !== "" && Number.isFinite(Number(value))) {
        if (!skipped) text = formatNumber(Number(value), style?.code, date1904);
        number = true;
      }
      if (text === "") continue;
      // Under a merged cell Excel shows only its first one; a file may fill the rest.
      if (areas.some((a) => column >= a.left && column <= a.right && !(column === a.left && rowNumber === a.top))) continue;
      if (rowHidden || isHidden(column)) hidden = true;
      else {
        if (!skipped) cells.set(column, { text, number, bold: style?.bold ?? false });
        last = Math.max(last, column);
      }
    }
    if (cells.size > 0) read.push({ number: rowNumber, cells, areas: areas.filter((a) => a.top === rowNumber && a.right > a.left) });
  }
  const drawn = drawable.filter((i) => i <= last);
  return {
    columns: drawn.map(columnLetters),
    rows: read.map((r) => ({
      number: r.number,
      cells: drawn.map((i) => {
        const cell = r.cells.get(i);
        const area = cell && r.areas.find((a) => a.left === i);
        return area ? { ...cell, span: drawn.filter((c) => c >= i && c <= area.right).length } : cell;
      }),
    })),
    cut: cut || last > lastDrawable,
    hidden,
    uncalculated,
    drawings: /<(?:[\w.-]+:)?drawing\s/.test(part.text.slice(part.text.lastIndexOf("sheetData>"))),
  };
}

/** `target` as written in the relationships of a part in `folder`. */
function resolve(folder: string, target: string): string {
  if (target.startsWith("/")) return target.slice(1).toLowerCase();
  const path = folder.split("/").filter(Boolean);
  for (const step of target.split("/")) {
    if (step === "..") path.pop();
    else if (step !== ".") path.push(step);
  }
  return path.join("/").toLowerCase();
}

export async function openWorkbook(bytes: Uint8Array<ArrayBuffer>): Promise<Workbook> {
  const parts = directory(bytes);
  const xml = async (name: string): Promise<Element | undefined> => {
    const part = parts.get(name);
    if (!part) return undefined;
    const { text, complete } = await unpack(bytes, part);
    if (!complete) throw new Error("too large");
    return parseXml(text);
  };
  const relations = async (name: string) => {
    const slash = name.lastIndexOf("/") + 1;
    const root = await xml(`${name.slice(0, slash)}_rels/${name.slice(slash)}.rels`);
    return children(root, "Relationship").map((r) => ({
      id: r.getAttribute("Id") ?? "",
      kind: (r.getAttribute("Type") ?? "").split("/").pop(),
      part: resolve(name.slice(0, slash), r.getAttribute("Target") ?? ""),
    }));
  };
  const main = (await relations("")).find((r) => r.kind === "officeDocument")?.part ?? "xl/workbook.xml";
  const [book, related] = await Promise.all([xml(main), relations(main)]);
  if (!book) throw new Error("not a workbook");
  const of = (kind: string) => related.find((r) => r.kind === kind)?.part ?? "";
  const [strings, styles] = await Promise.all([
    xml(of("sharedStrings")).then((root) => children(root, "si").map(stringText)),
    xml(of("styles")).then(readStyles),
  ]);
  const date1904 = isOn(child(book, "workbookPr")?.getAttribute("date1904") ?? null);
  const listed = children(child(book, "sheets"), "sheet");
  const open = listed.filter((s) => !/hidden/i.test(s.getAttribute("state") ?? ""));
  if (open.length === 0) throw new Error("no sheet to show");
  return {
    hiddenSheets: open.length < listed.length,
    sheets: open.map((s) => ({
      name: s.getAttribute("name") ?? "",
      read: async () => {
        const part = parts.get(related.find((r) => r.id === relationId(s) && r.kind === "worksheet")?.part ?? "");
        // A sheet that is only a chart, or a part that is missing.
        if (!part) throw new Error("not a sheet of cells");
        return readSheet(await unpack(bytes, part), strings, styles, date1904);
      },
    })),
  };
}
