// Reads a CSV or TSV file for the side panel's table (docs/SIDE-PANEL.md).

/** Rows and columns the table draws. The file itself is always whole. */
export const MAX_TABLE_ROWS = 1000;
export const MAX_TABLE_COLUMNS = 60;

export type ParsedTable = {
  header: string[];
  rows: string[][];
  /** Rows and columns in what was read, drawn or not. */
  totalRows: number;
  totalColumns: number;
};

/** UTF-8, or Windows-1252 for a file older spreadsheet programs wrote. */
export function decodeText(bytes: Uint8Array, complete = true): string {
  try {
    // stream: a file cut at the size limit may end inside a character.
    return new TextDecoder("utf-8", { fatal: true }).decode(bytes, { stream: !complete });
  } catch {
    return new TextDecoder("windows-1252").decode(bytes);
  }
}

/** The separator the first line uses most: a comma, semicolon or tab. */
function separatorOf(text: string): string {
  const counts: Record<string, number> = { ",": 0, ";": 0, "\t": 0 };
  let quoted = false;
  for (const ch of text) {
    if (ch === '"') quoted = !quoted;
    else if (!quoted && (ch === "\n" || ch === "\r")) break;
    else if (!quoted && ch in counts) counts[ch]++;
  }
  return Object.entries(counts).reduce((best, next) => (next[1] > best[1] ? next : best))[0];
}

/**
 * Parses the file's text. A .tsv file is split at tabs whatever its text holds;
 * a .csv file may use a comma, a semicolon or a tab. `complete` is false for a file that was cut at the
 * size limit: its last line may be half a row, so it is left out.
 */
export function parseTable(text: string, name: string, complete = true): ParsedTable {
  const separator = /\.tsv$/i.test(name) ? "\t" : separatorOf(text);
  const kept: string[][] = [];
  let row: string[] = [];
  let cell = "";
  let quoted = false;
  let total = 0;
  let columns = 0;
  const endCell = () => {
    row.push(cell);
    cell = "";
  };
  const endRow = () => {
    endCell();
    // A blank line is not a row.
    if (row.length > 1 || row[0] !== "") {
      total++;
      columns = Math.max(columns, row.length);
      if (kept.length <= MAX_TABLE_ROWS) kept.push(row.slice(0, MAX_TABLE_COLUMNS));
    }
    row = [];
  };
  for (let i = 0; i < text.length; i++) {
    const ch = text[i];
    if (quoted) {
      if (ch !== '"') cell += ch;
      else if (text[i + 1] === '"') {
        cell += '"';
        i++;
      } else quoted = false;
    } else if (ch === '"' && cell === "") quoted = true;
    else if (ch === separator) endCell();
    else if (ch === "\n") endRow();
    else if (ch === "\r") {
      if (text[i + 1] !== "\n") endRow();
    } else cell += ch;
  }
  if (complete && (cell !== "" || row.length > 0)) endRow();
  const [header = [], ...rows] = kept;
  return { header, rows, totalRows: Math.max(0, total - 1), totalColumns: columns };
}
