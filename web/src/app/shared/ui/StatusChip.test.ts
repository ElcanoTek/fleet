import { describe, expect, it } from "vitest";
import { runStateTone } from "./StatusChip";

// The live task stream names a run's end in its own words (internal/runner
// terminalStreamStatus: succeeded, failed, stopped, sleeping, paused), and the
// live view's chip shows them on the shared run-state chip. succeeded,
// stopped, sleeping and paused take the colour of the task status they end in
// (success, cancelled, paused_awaiting_wake, paused_awaiting_input), so the
// live view and the task's badge agree: a sleeping run is calm, never the red
// of a failure. failed is the error colour whatever the task becomes (error,
// dead_lettered, or scheduled for a retry).
describe("runStateTone for the live stream's words", () => {
  it.each([
    ["succeeded", "success"],
    ["stopped", "cancelled"],
    ["sleeping", "paused_awaiting_wake"],
    ["paused", "paused_awaiting_input"],
  ])("colours %s like the task status %s", (word, taskStatus) => {
    expect(runStateTone(word)).toBe(runStateTone(taskStatus));
  });

  it.each([
    ["running", "run-running"],
    ["succeeded", "run-success"],
    ["failed", "run-error"],
    ["stopped", "run-cancelled"],
    ["sleeping", "run-leased"],
    ["paused", "run-warning"],
  ])("gives %s the %s tone", (word, tone) => {
    expect(runStateTone(word)).toBe(tone);
  });

  it("keeps the red error tone for a failure only", () => {
    const red = ["running", "succeeded", "stopped", "sleeping", "paused", "leased"].filter(
      (word) => runStateTone(word) === "run-error",
    );
    expect(red).toEqual([]);
  });
});
