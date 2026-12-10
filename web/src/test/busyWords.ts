// The words that say a control or a flag is waiting for work to finish
// (Save → saving, Delete → deleting, …). Shared by the source checks that
// look for such flags: app/focusKeptWhileBusy.test.ts (a control disabled
// while busy keeps the focus) and app/tabPanels.test.ts (a form kept in page
// memory keeps its in-flight flag there too).
export const BUSY =
  /busy|saving|pending|loading|submitting|deleting|working|sending|inflight|running|creating|removing|updating|launching|testing|fetching|stopping|archiving|uploading|starting|restoring|exporting|importing|refreshing|applying|resetting|moving|cancell?ing|joining|leaving|revoking|confirming|transferring|drafting|promoting|connecting|generating|downloading|rotating|retrying|approving|rejecting|processing|toggling/i;
