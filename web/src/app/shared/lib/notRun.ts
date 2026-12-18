// A tool call fleet did not run because its run had ended before the call
// started: a Stop, a time or cost limit, a lost lease, a shutdown, a scheduled
// run's own park, or (in chat) a server restart that came before the call was
// dispatched or answered (crash recovery: the journal shows no dispatch and the
// stream no answer). Nothing failed, so the chat chip and the run log draw it
// as not run rather than as an error.
//
// The result carries the structured `not_run` flag (the tool.result event, the
// persisted chat row, the run log). The text below is only the fallback for a
// record without the flag. It is internal/agentcore NotRunRefusal, and
// transcripts keep it, so if the Go text changes, add the new text here and
// keep the old one.
export const NOT_RUN_TEXTS: readonly string[] = [
  "Not run: the run ended before this call started, so it did nothing.",
];

/**
 * The result text of a record row fleet declined because the record could not
 * be written (httpapi's abandonedRecordText): the action was not run, and no
 * person declined it. Matched exactly, like the timed-out prefix: the row is
 * rejected and carries no outcome flags.
 */
export const UNWRITTEN_RECORD_TEXT = "Not run without asking: its record could not be written.";

/** Whether a declined approval row is a record that was not run (UNWRITTEN_RECORD_TEXT). */
export function isUnwrittenRecord(status: string, text: string | undefined): boolean {
  return status === "rejected" && text === UNWRITTEN_RECORD_TEXT;
}

/** Whether a tool result is fleet's not-run result: an error flagged not run, or one with its exact text. */
export function isNotRunResult(isError: boolean, notRun: boolean | undefined, text: string | undefined): boolean {
  if (!isError) return false;
  return notRun === true || (text !== undefined && NOT_RUN_TEXTS.includes(text));
}
