# `xlsx_workbook`: editing the XML without rewriting it

`xlsx_workbook` (`inspect`, `set_cell`, `rename_sheet`) edits a workbook's
package directly, so charts, pivots and extension parts a spreadsheet library
would drop survive. It used regular expressions on the raw XML, and they went
wrong in ways nobody saw:

- a relationship whose `Target` came before its `Id`, which is legal and common,
  was "not found", so the edit failed;
- a self-closing `<c r="A1"/>` matched up to the end of the **next** cell, which
  was deleted with its value or formula;
- `$1` in a value was read as a capture group, so `$1,234.56` was stored as
  something else.

## What shipped

- **Reads go through `encoding/xml`** (`internal/tools/xlsx_xml.go`): sheets,
  relationships and formula counts, whatever the attribute order, quoting or
  namespace prefix.
- **Edits are splices.** The decoder gives the byte range of the one cell, row
  or attribute to change; only those bytes are replaced. Every other byte of
  the part, and every other part, stays as it was. (The ZIP container itself is
  written again, as before.)
- **`set_cell`** writes a text cell and keeps the cell's style. A new cell or
  row is inserted in its sorted place; an empty `<row/>` or `<sheetData/>` is
  opened up. The value is written as given, `$` included.
- **Relationship targets** are resolved from the part that owns them (absolute
  `/xl/…` or relative) and must stay inside the package. An `External` target,
  a URL or a path that climbs out is refused.
- **`rename_sheet`** changes the sheet's name attribute, the references to it in
  defined names, and the title list in `docProps/app.xml`.
- **`inspect`** adds `invalid_worksheet_parts` when a worksheet is not
  well-formed XML; its formulas are not in the counts.

The decompression budget (`MaxXLSXDecompressedBytes`, `MaxXLSXParts`) is
unchanged.

## Limits

- `set_cell` writes text only, as before: `$5` becomes the text "$5", not a
  number with a currency format.
- A cell whose shared or array formula fills other cells is refused, because
  overwriting it would break them.
- `rename_sheet` does not rewrite references inside cell formulas or charts.
- Nothing is recalculated: a formula that reads an edited cell keeps its cached
  value until a spreadsheet application recalculates it.
