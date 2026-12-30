import { describe, expect, it } from "vitest";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueuedInputs, queuedInputStatus } from "./QueuedInputs";
import type { QueuedInput, SendNowInterrupt } from "./useTurnStream";

// docs/INPUT-QUEUE.md, "What the person sees": every waiting row says what
// will happen to it, and Send now answers at once.
const row = (over: Partial<QueuedInput> = {}): QueuedInput => ({
  id: "q1",
  client_input_id: "c-q1",
  mode: "steer",
  state: "queued",
  position: 1,
  message_preview: "use a $13 floor instead",
  has_attachments: false,
  ...over,
});

describe("queuedInputStatus", () => {
  it("says when the assistant will read a steer, by name", () => {
    expect(queuedInputStatus(row(), "Victoria")).toBe("Victoria will read this at the next step");
    expect(queuedInputStatus(row(), "")).toBe("Read at the next step");
  });
  it("says a queued row or one with attachments runs after the answer", () => {
    expect(queuedInputStatus(row({ mode: "queued" }), "Victoria")).toBe("Runs after this answer");
    expect(queuedInputStatus(row({ has_attachments: true }), "Victoria")).toBe(
      "Has attachments: runs after this answer",
    );
  });
  it("says a steer the turn has taken is being read", () => {
    expect(queuedInputStatus(row({ state: "injected" }), "Victoria")).toBe("Victoria is reading this now");
  });
  it("Send now: sending now, or finishing a change first", () => {
    expect(queuedInputStatus(row(), "Victoria", "pending")).toBe("Sending now…");
    expect(queuedInputStatus(row(), "Victoria", "now")).toBe("Sending now…");
    expect(queuedInputStatus(row(), "Victoria", "after_write")).toBe("Finishing a change, then sending");
  });
});

// docs/BUDGETS.md: a held row says why it waits and until when.
describe("a row the sender's budget holds", () => {
  const held = row({ mode: "queued", budget_held_until: Date.UTC(2030, 0, 2, 12) / 1000 });
  it("says so instead of when it runs", () => {
    expect(queuedInputStatus(held, "Victoria")).toMatch(/^Budget limit reached: waits until .*2030/);
    expect(queuedInputStatus(row({ mode: "queued", budget_held_until: 0 }), "Victoria")).toBe("Runs after this answer");
  });
  it("can still be removed", () => {
    render(<QueuedInputs items={[held]} onRemove={() => {}} onSendNow={async () => undefined} assistantName="Victoria" />);
    expect(screen.getByRole("status")).toHaveTextContent("Budget limit reached");
    expect(screen.getByRole("button", { name: /remove/i })).toBeInTheDocument();
  });
});

describe("QueuedInputs Send now", () => {
  it("shows Sending now… at once, then what the server answered", async () => {
    let answer: (v: SendNowInterrupt) => void = () => {};
    const onSendNow = () => new Promise<SendNowInterrupt>((resolve) => (answer = resolve));
    render(<QueuedInputs items={[row()]} onRemove={() => {}} onSendNow={onSendNow} assistantName="Victoria" />);
    const button = screen.getByRole("button", { name: "Send now" });
    expect(button).toHaveAttribute("data-tip-top", "Stops Victoria and sends this now");
    fireEvent.click(button);
    expect(screen.getByRole("status")).toHaveTextContent("Sending now…");
    expect(screen.queryByRole("button", { name: "Send now" })).not.toBeInTheDocument();
    answer("after_write");
    await waitFor(() => expect(screen.getByRole("status")).toHaveTextContent("Finishing a change, then sending"));
  });

  it("offers Send now again when the request failed", async () => {
    render(<QueuedInputs items={[row()]} onRemove={() => {}} onSendNow={async () => undefined} assistantName="Victoria" />);
    fireEvent.click(screen.getByRole("button", { name: "Send now" }));
    await waitFor(() => expect(screen.getByRole("button", { name: "Send now" })).toBeInTheDocument());
    expect(screen.getByRole("status")).toHaveTextContent("Victoria will read this at the next step");
  });

  it("goes back to waiting when nothing was stopped (another person's turn)", async () => {
    render(
      <QueuedInputs items={[row()]} onRemove={() => {}} onSendNow={async () => "none" as const} assistantName="Victoria" />,
    );
    fireEvent.click(screen.getByRole("button", { name: "Send now" }));
    await waitFor(() => expect(screen.getByRole("button", { name: "Remove from queue" })).toBeInTheDocument());
    expect(screen.getByRole("status")).toHaveTextContent("Victoria will read this at the next step");
  });
});
