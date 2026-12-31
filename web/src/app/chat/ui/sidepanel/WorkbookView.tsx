import { useEffect, useMemo, useState } from "react";
import { t as tr, tCount } from "@/app/lib/i18n";
import { ScrollRegion } from "@/app/shared/ui/ScrollRegion";
import { cn } from "@/lib/utils";
import { CannotShow, Loading } from "./states";
import { openWorkbook, type Sheet, type SheetCell, type Workbook } from "./xlsx";

type Shown = { workbook: Workbook; name: string; sheet: Sheet | null };

/** An Excel workbook, one sheet at a time (xlsx.ts). */
export default function WorkbookView({ bytes, name }: { bytes: Uint8Array<ArrayBuffer>; name: string }) {
  const [picked, setPicked] = useState<string | null>(null);
  const [shown, setShown] = useState<Shown | "loading" | "failed">("loading");
  const opening = useMemo(() => openWorkbook(bytes).catch(() => null), [bytes]);
  // What is on screen stays until the next sheet, or the file's new version, is read.
  useEffect(() => {
    let stale = false;
    const show = (next: Shown | "failed") => {
      if (!stale) setShown(next);
    };
    void opening.then(async (workbook) => {
      if (!workbook) return show("failed");
      // A new version of the file may not have the sheet that was open.
      const at = workbook.sheets.find((s) => s.name === picked) ?? workbook.sheets[0];
      const sheet = await at.read().catch(() => null);
      show({ workbook, name: at.name, sheet });
    });
    return () => {
      stale = true;
    };
  }, [opening, picked]);

  if (shown === "loading") return <Loading />;
  if (shown === "failed") return <CannotShow />;
  const { workbook, sheet } = shown;
  return (
    <>
      {sheet ? <SheetTable key={shown.name} sheet={sheet} label={`${name}, ${shown.name}`} hiddenSheets={workbook.hiddenSheets} /> : <CannotShow />}
      {workbook.sheets.length > 1 ? (
        <div role="group" aria-label={tr("Sheets")} className="side-panel-sheets" data-testid="side-panel-sheets">
          {workbook.sheets.map((s) => (
            <button
              key={s.name}
              type="button"
              aria-pressed={s.name === shown.name}
              className={cn(
                "shrink-0 rounded-[var(--radius-md)] px-2 py-1 text-[0.75rem] transition focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)] any-pointer-coarse:py-2",
                s.name === shown.name
                  ? "bg-[var(--color-overlay-strong)] font-medium text-[var(--color-text-primary)]"
                  : "text-[var(--color-text-secondary)] hover:bg-[var(--color-overlay-soft)] hover:text-[var(--color-text-primary)]",
              )}
              onClick={() => setPicked(s.name)}
            >
              <span dir="auto">{s.name}</span>
            </button>
          ))}
        </div>
      ) : null}
    </>
  );
}

/** Whether a cell merged across this column is drawn in its place. */
function covered(cells: (SheetCell | undefined)[], column: number): boolean {
  return cells.some((c, i) => c?.span !== undefined && i < column && column < i + c.span);
}

function SheetTable({ sheet, label, hiddenSheets }: { sheet: Sheet; label: string; hiddenSheets: boolean }) {
  const notes = [
    sheet.cut
      ? tr("This is only part of the sheet. Download the file to see everything.")
      : tCount(sheet.rows.length, "{0} row", "{0} rows"),
    sheet.uncalculated ? tr("Some formulas have no saved result, so they are shown as written. Excel works them out when it opens the file.") : null,
    sheet.hidden || hiddenSheets ? tr("Rows, columns or sheets hidden in the file are not shown here.") : null,
    sheet.drawings ? tr("Charts and pictures on the sheet are not shown here.") : null,
  ].filter(Boolean);
  return (
    <>
      {sheet.rows.length === 0 ? (
        <p className="min-h-0 flex-1 p-4 text-[0.8125rem] text-[var(--color-text-muted)]">{tr("This sheet is empty.")}</p>
      ) : (
        <ScrollRegion axis="both" className="side-panel-table side-panel-sheet" label={label} testId="side-panel-sheet">
          <table>
            <thead>
              <tr>
                <td aria-hidden="true" />
                {sheet.columns.map((c) => (
                  <th key={c} scope="col">
                    {c}
                  </th>
                ))}
              </tr>
            </thead>
            <tbody>
              {sheet.rows.map((row) => (
                <tr key={row.number}>
                  <th scope="row">{row.number}</th>
                  {row.cells.map((cell, i) =>
                    covered(row.cells, i) ? null : (
                      <td
                        key={sheet.columns[i]}
                        colSpan={cell?.span}
                        dir="auto"
                        data-number={cell?.number || undefined}
                        data-bold={cell?.bold || undefined}
                      >
                        {cell?.text}
                      </td>
                    ),
                  )}
                </tr>
              ))}
            </tbody>
          </table>
        </ScrollRegion>
      )}
      <p className="shrink-0 border-t border-[var(--color-border)] px-3 py-1.5 text-[0.72rem] text-[var(--color-text-muted)]" data-testid="side-panel-table-size">
        {notes.map((note) => (
          <span key={note} className="block">
            {note}
          </span>
        ))}
      </p>
    </>
  );
}
