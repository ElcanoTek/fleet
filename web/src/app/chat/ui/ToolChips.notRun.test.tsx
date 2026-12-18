import { describe, expect, it } from "vitest";
import { fireEvent, render, screen } from "@testing-library/react";
import { ToolChip, isNotRun } from "./ToolChips";
import type { ToolCall } from "./history";
import { NOT_RUN_TEXTS } from "@/app/shared/lib/notRun";

// A call fleet did not run because its turn ended before the call started (a
// Stop while an earlier call of the same step ran, a limit, a restart) comes
// back as an is_err result flagged not_run (internal/agentcore NotRunRefusal),
// so the model knows it did nothing. Nothing failed, so the chip is not drawn
// red: it says the call was not run. useTurnStream.contract.test.ts pins the
// flag against the producer's recording.

const NOT_RUN = NOT_RUN_TEXTS[0];

function call(resultText: string, state: ToolCall["state"] = "error", notRun?: boolean): ToolCall {
  return { id: "call_2", name: "write_file", input: "{}", resultText, state, ...(notRun ? { notRun } : {}) };
}

describe("isNotRun", () => {
  it("is true for a result flagged not run, whatever its text", () => {
    expect(isNotRun(call("[fleet] This tool call was refused or blocked before execution and then the server restarted. It did NOT execute; no side effect occurred.", "error", true))).toBe(true);
    expect(isNotRun(call(NOT_RUN, "error", true))).toBe(true);
  });

  it("falls back to fleet's exact text on a record without the flag", () => {
    expect(isNotRun(call(NOT_RUN))).toBe(true);
  });

  it("stays an error for a tool's own text with the same words", () => {
    expect(isNotRun(call(`upstream said: ${NOT_RUN}`))).toBe(false);
    expect(isNotRun(call("Not run: the server was busy."))).toBe(false);
  });

  it("only applies to an error chip", () => {
    expect(isNotRun(call(NOT_RUN, "done", true))).toBe(false);
    expect(isNotRun(call(NOT_RUN, "pending"))).toBe(false);
  });
});

describe("ToolChip for a call that was not run", () => {
  it("renders neutral, marked not run, and its result is not shown as an error", () => {
    render(<ToolChip tc={call(NOT_RUN, "error", true)} taskTrackerDisplay={null} notRun />);
    const chip = screen.getByRole("button");
    expect(chip.getAttribute("style")).not.toContain("--color-danger");
    expect(screen.getByTestId("tool-chip-not-run").textContent).toBe("· not run");
    fireEvent.click(chip);
    expect(screen.getByText(NOT_RUN)).toBeTruthy();
  });

  it("keeps the red error chip by default", () => {
    render(<ToolChip tc={call(NOT_RUN)} taskTrackerDisplay={null} />);
    expect(screen.getByRole("button").getAttribute("style")).toContain("--color-danger");
    expect(screen.queryByTestId("tool-chip-not-run")).toBeNull();
  });
});
