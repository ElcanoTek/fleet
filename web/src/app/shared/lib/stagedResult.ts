// The result a staging gate gives a call that did what it is for: it put a
// card in front of the user, or found that no card was due, instead of running
// a tool. It travels as an error result so the model does not count the call
// as run, but nothing failed. The same list as internal/agentcore/
// staged_result.go (TestStagedResultPrefixesMatchWeb compares them), here by
// tool, so another tool's error that starts with the same words stays an
// error. A gate's _FAILED and _UNAVAILABLE answers are failures and not here.
const STAGED_PREFIXES: Readonly<Record<string, readonly string[]>> = {
  propose_memory: ["MEMORY_PROPOSED:", "MEMORY_NOT_NEEDED:"],
  propose_note: ["NOTE_PROPOSED:"],
  propose_skill: ["SKILL_PROPOSED:"],
  preview_email: ["PREVIEW_DISPLAYED:"],
};

/** Whether a tool's error result is a staging gate's success, not a failure. */
export function isStagedResult(tool: string, text: string | undefined): boolean {
  const start = text?.trimStart() ?? "";
  return Object.hasOwn(STAGED_PREFIXES, tool) && STAGED_PREFIXES[tool].some((p) => start.startsWith(p));
}
