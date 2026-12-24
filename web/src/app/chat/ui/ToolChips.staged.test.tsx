import { describe, expect, it } from "vitest";
import { fireEvent, render, screen } from "@testing-library/react";
import { ToolChip, isStagedForApproval, stagedApprovalIds } from "./ToolChips";
import type { ToolCall } from "./history";

// A critical call fleet stages for approval resolves its tool call with the
// gate's is_err APPROVAL_REQUIRED placeholder, so the chip used to render red,
// as if the call had failed, right above the card asking the person to
// approve it. A staged call is waiting, not failed.

const APPROVAL_ID = "4f1d2c3b-aaaa-bbbb-cccc-000000000001";
const STAGED =
  `APPROVAL_REQUIRED: mcp_indexexchange_mcp_ix_execute_plan is a critical action and has been staged for explicit user approval (approval_id=${APPROVAL_ID}). ` +
  "Do NOT retry, and do NOT attempt the same change through a different tool.";

function call(resultText: string, state: ToolCall["state"] = "error"): ToolCall {
  return { id: "call_1", name: "mcp_indexexchange_mcp_ix_execute_plan", input: "{}", resultText, state };
}

describe("isStagedForApproval", () => {
  const ids = stagedApprovalIds([{ id: APPROVAL_ID }]);

  it("is true for the gate's placeholder naming a card of the message", () => {
    expect(isStagedForApproval(call(STAGED), ids)).toBe(true);
  });

  it("covers every gate wording that names an approval id", () => {
    for (const text of [
      `APPROVAL_REQUIRED: this send_email call has been staged for explicit user approval (approval_id=${APPROVAL_ID}). Do NOT retry.`,
      `APPROVAL_REQUIRED: risky command — staged for user approval (approval_id=${APPROVAL_ID}). Do NOT retry.`,
      `APPROVAL_REQUIRED: the scheduled task has been staged for explicit user approval (approval_id=${APPROVAL_ID}). Do NOT retry.`,
    ]) {
      expect(isStagedForApproval(call(text), ids)).toBe(true);
    }
  });

  it("stays an error when staging failed (no approval id)", () => {
    const failed =
      "APPROVAL_REQUIRED: mcp_x_update_deal is a critical action. Could not stage it for user approval (db down). Ask the user what to do.";
    expect(isStagedForApproval(call(failed), ids)).toBe(false);
  });

  it("stays an error when the id names no card of the message", () => {
    expect(isStagedForApproval(call(STAGED), stagedApprovalIds([{ id: "another-card" }]))).toBe(false);
    expect(isStagedForApproval(call(STAGED), stagedApprovalIds(undefined))).toBe(false);
  });

  it("stays an error for a tool's own text that only contains the words", () => {
    expect(isStagedForApproval(call(`upstream said: ${STAGED}`), ids)).toBe(false);
    expect(isStagedForApproval(call("APPROVAL_BLOCKED: another write is waiting"), ids)).toBe(false);
  });

  it("only applies to an error chip", () => {
    expect(isStagedForApproval(call(STAGED, "done"), ids)).toBe(false);
    expect(isStagedForApproval(call(STAGED, "pending"), ids)).toBe(false);
  });
});

describe("ToolChip for a staged call", () => {
  it("renders neutral, marked sent for approval, and its result is not shown as an error", () => {
    render(<ToolChip tc={call(STAGED)} taskTrackerDisplay={null} stagedForApproval />);
    const chip = screen.getByRole("button");
    expect(chip.getAttribute("style")).not.toContain("--color-danger");
    // The tag claims nothing about the card's state (pending, expired,
    // running, decided): the card says how it went.
    expect(screen.getByTestId("tool-chip-staged").textContent).toBe("· sent for approval");
    fireEvent.click(chip);
    expect(screen.getByText(/staged for explicit user approval/)).toBeTruthy();
  });

  it("keeps the red error chip by default", () => {
    render(<ToolChip tc={call(STAGED)} taskTrackerDisplay={null} />);
    const chip = screen.getByRole("button");
    expect(chip.getAttribute("style")).toContain("--color-danger");
    expect(screen.queryByTestId("tool-chip-staged")).toBeNull();
  });
});

// A proposal or a preview does its work by putting a card up: its result is an
// is_err placeholder, and nothing failed.
describe("ToolChip for a staging gate's answer", () => {
  const red = (name: string, resultText: string) => {
    const { container, unmount } = render(<ToolChip tc={{ ...call(resultText), name }} taskTrackerDisplay={null} />);
    fireEvent.click(screen.getByRole("button"));
    const isRed = container.innerHTML.includes("--color-danger");
    unmount();
    return isRed;
  };

  it("is neutral for a card that was put up, or not needed", () => {
    expect(red("propose_memory", "MEMORY_PROPOSED: this memory has been staged for user confirmation (proposal_id=p1).")).toBe(false);
    expect(red("propose_memory", "MEMORY_NOT_NEEDED: this is already one of the user's saved memories.")).toBe(false);
    expect(red("propose_note", "NOTE_PROPOSED: staged for admin review (proposal_id=n1).")).toBe(false);
    expect(red("propose_skill", "SKILL_PROPOSED: staged for the user's review (proposal_id=s1).")).toBe(false);
    expect(red("preview_email", "PREVIEW_DISPLAYED: the user is now viewing your draft.")).toBe(false);
  });

  it("stays red for a failure, and for another tool's error in the same words", () => {
    expect(red("propose_memory", "MEMORY_PROPOSAL_FAILED: could not stage proposal (db down).")).toBe(true);
    expect(red("propose_memory", "MEMORY_PROPOSAL_UNAVAILABLE: saving user memories is not enabled.")).toBe(true);
    expect(red("bash", "MEMORY_PROPOSED: echoed")).toBe(true);
    expect(red("constructor", "boom")).toBe(true);
  });
});
