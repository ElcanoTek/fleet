// Builds small workbooks for tests, as Office lays them out.
import { deflateRawSync } from "node:zlib";

export type TestSheet = {
  name: string;
  /** The XML inside sheetData. */
  rows: string;
  cols?: string;
  after?: string;
  before?: string;
  state?: "hidden" | "veryHidden";
};

function zip(files: Record<string, string>, stored: boolean): Uint8Array<ArrayBuffer> {
  const local: Buffer[] = [];
  const central: Buffer[] = [];
  let at = 0;
  for (const [name, text] of Object.entries(files)) {
    const raw = Buffer.from(text);
    const data = stored ? raw : deflateRawSync(raw);
    const head = Buffer.alloc(30);
    head.writeUInt32LE(0x04034b50, 0);
    head.writeUInt16LE(stored ? 0 : 8, 8);
    head.writeUInt32LE(data.length, 18);
    head.writeUInt32LE(raw.length, 22);
    head.writeUInt16LE(name.length, 26);
    const entry = Buffer.alloc(46);
    entry.writeUInt32LE(0x02014b50, 0);
    entry.writeUInt16LE(stored ? 0 : 8, 10);
    entry.writeUInt32LE(data.length, 20);
    entry.writeUInt32LE(raw.length, 24);
    entry.writeUInt16LE(name.length, 28);
    entry.writeUInt32LE(at, 42);
    local.push(head, Buffer.from(name), data);
    central.push(entry, Buffer.from(name));
    at += 30 + name.length + data.length;
  }
  const directory = Buffer.concat(central);
  const end = Buffer.alloc(22);
  end.writeUInt32LE(0x06054b50, 0);
  end.writeUInt16LE(Object.keys(files).length, 8);
  end.writeUInt16LE(Object.keys(files).length, 10);
  end.writeUInt32LE(directory.length, 12);
  end.writeUInt32LE(at, 16);
  return new Uint8Array(Buffer.concat([...local, directory, end]));
}

export function workbookBytes({
  sheets,
  strings = [],
  styles = "",
  prefix = "",
  stored = false,
}: {
  sheets: TestSheet[];
  /** Each a whole <si>. */
  strings?: string[];
  /** The XML inside styleSheet. */
  styles?: string;
  prefix?: string;
  stored?: boolean;
}): Uint8Array<ArrayBuffer> {
  const main = "http://schemas.openxmlformats.org/spreadsheetml/2006/main";
  const rel = "http://schemas.openxmlformats.org/officeDocument/2006/relationships";
  const relation = (id: string, kind: string, target: string) => `<Relationship Id="${id}" Type="${rel}/${kind}" Target="${target}"/>`;
  const relations = (inner: string) => `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">${inner}</Relationships>`;
  const files: Record<string, string> = {
    "_rels/.rels": relations(relation("rId1", "officeDocument", "xl/workbook.xml")),
    "xl/workbook.xml": `<workbook xmlns="${main}" xmlns:r="${rel}"><sheets>${sheets
      .map((s, i) => `<sheet name="${s.name}" sheetId="${i + 1}"${s.state ? ` state="${s.state}"` : ""} r:id="s${i}"/>`)
      .join("")}</sheets></workbook>`,
    "xl/_rels/workbook.xml.rels": relations(
      sheets.map((_, i) => relation(`s${i}`, "worksheet", i % 2 ? `/xl/worksheets/sheet${i}.xml` : `worksheets/sheet${i}.xml`)).join("") +
        relation("strings", "sharedStrings", "sharedStrings.xml") +
        relation("styles", "styles", "styles.xml"),
    ),
    "xl/sharedStrings.xml": `<sst xmlns="${main}">${strings.join("")}</sst>`,
    "xl/styles.xml": `<styleSheet xmlns="${main}">${styles}</styleSheet>`,
  };
  sheets.forEach((s, i) => {
    const p = prefix;
    files[`xl/worksheets/sheet${i}.xml`] =
      `${s.before ?? ""}<${p}worksheet xmlns${p ? ":x" : ""}="${main}" xmlns:r="${rel}">${s.cols ?? ""}<${p}sheetData>${s.rows}</${p}sheetData>${s.after ?? ""}</${p}worksheet>`;
  });
  return zip(files, stored);
}
