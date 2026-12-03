// Shared geometry for the column charts on /analytics (Spend & Budgets and
// Team Adoption).

// Width budget, in viewBox units, for a gridline value drawn as
// .usage-axis-text (10px Nebula Sans): GRID_LABEL_CHAR per character plus
// GRID_LABEL_SLACK. Measured, digits and lower-case letters are about 5 units
// wide and "M" about 11, so "2M" (16) is the tightest fit; the budget keeps
// every label inside the chart's left edge, which
// e2e/mocked/usage-chart-axis.spec.ts checks on the rendered text in en, es
// and pt.
const GRID_LABEL_CHAR = 5.5;
const GRID_LABEL_SLACK = 8;

// The space between a gridline value and the first column.
export const GRID_LABEL_GAP = 6;

// gridLabelGutter returns the width of the left gutter that holds a column
// chart's gridline values, sized for the longest label. Columns start after
// it, so no value is drawn on top of a column (at the right edge the labels
// sat on the newest columns, #2105).
export function gridLabelGutter(labels: string[]): number {
  const longest = Math.max(0, ...labels.map((l) => l.length));
  return Math.ceil(longest * GRID_LABEL_CHAR + GRID_LABEL_SLACK) + GRID_LABEL_GAP;
}
