import { describe, expect, it } from "vitest";
import { fireEvent, render, screen } from "@testing-library/react";
import { NOT_RUN_AFTER_STOP, ToolChip, isNotRunAfterStop } from "./ToolChips";
import type { ToolCall } from "./history";

// A Stop that lands while a step's first call runs keeps the step's other
// calls from starting: fleet answers each with its fixed not-run text as an
// is_err result (internal/agentcore NotRunRefusal), so the model knows they
// did nothing. Nothing failed, so the chip is not drawn red: it says the call
// was not run. useTurnStream.contract.test.ts pins the text against the
// producer's recording.

function call(resultText: string, state: ToolCall["state"] = "error"): ToolCall {
  return { id: "call_2", name: "write_file", input: "{}", resultText, state };
}

describe("isNotRunAfterStop", () => {
  it("is true for fleet's not-run result in a stopped turn", () => {
    expect(isNotRunAfterStop(call(NOT_RUN_AFTER_STOP), true)).toBe(true);
  });

  it("stays an error in a turn that was not stopped", () => {
    expect(isNotRunAfterStop(call(NOT_RUN_AFTER_STOP), false)).toBe(false);
    expect(isNotRunAfterStop(call(NOT_RUN_AFTER_STOP), undefined)).toBe(false);
  });

  it("stays an error for a tool's own text with the same words", () => {
    expect(isNotRunAfterStop(call(`upstream said: ${NOT_RUN_AFTER_STOP}`), true)).toBe(false);
    expect(isNotRunAfterStop(call("Not run: the server was busy."), true)).toBe(false);
  });

  it("only applies to an error chip", () => {
    expect(isNotRunAfterStop(call(NOT_RUN_AFTER_STOP, "done"), true)).toBe(false);
    expect(isNotRunAfterStop(call(NOT_RUN_AFTER_STOP, "pending"), true)).toBe(false);
  });
});

describe("ToolChip for a call that was not run", () => {
  it("renders neutral, marked not run, and its result is not shown as an error", () => {
    render(<ToolChip tc={call(NOT_RUN_AFTER_STOP)} taskTrackerDisplay={null} notRun />);
    const chip = screen.getByRole("button");
    expect(chip.getAttribute("style")).not.toContain("--color-danger");
    expect(screen.getByTestId("tool-chip-not-run").textContent).toBe("· not run");
    fireEvent.click(chip);
    expect(screen.getByText(NOT_RUN_AFTER_STOP)).toBeTruthy();
  });

  it("keeps the red error chip by default", () => {
    render(<ToolChip tc={call(NOT_RUN_AFTER_STOP)} taskTrackerDisplay={null} />);
    expect(screen.getByRole("button").getAttribute("style")).toContain("--color-danger");
    expect(screen.queryByTestId("tool-chip-not-run")).toBeNull();
  });
});
