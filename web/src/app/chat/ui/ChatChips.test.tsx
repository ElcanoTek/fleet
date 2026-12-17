import { afterEach, describe, expect, it } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";

import { ConversationTotalsChip, SummaryBanner } from "./ChatChips";
import type { Message } from "./history";

// The chat's one-line totals and the summary banner's caption are parts
// joined by " · ": a separator between two parts, never before the first and
// never missing between two.

afterEach(() => cleanup());

const turn = (over: Partial<NonNullable<Message["summary"]>> = {}): Message => ({
  id: 1,
  role: "assistant",
  content: "Done.",
  state: "done",
  summary: {
    costUsd: 0.5,
    promptTokens: 1000,
    completionTokens: 100,
    cachedTokens: 400,
    cacheCreationTokens: 0,
    durationMs: 1000,
    ...over,
  },
});

describe("ConversationTotalsChip", () => {
  it("separates the turn count from the cache rate when there is no context usage", () => {
    render(<ConversationTotalsChip messages={[turn()]} usage={null} />);
    const line = screen.getByText(/cached/).closest("p") as HTMLElement;
    // Without usage the turn count is the last part; it used to run into the
    // cache rate ("40% cached1 turn").
    expect(line).toHaveTextContent(/40% cached · 1 turn$/);
    // The screen reader's lead-in, then the line.
    expect(line).toHaveTextContent(/^Conversation totals: Σ /);
  });

  it("puts the context usage last, after a separator", () => {
    render(
      <ConversationTotalsChip
        messages={[turn()]}
        usage={{ used: 50_000, capacity: 200_000, fraction: 0.25, severity: "ok" }}
      />,
    );
    const line = screen.getByText(/cached/).closest("p") as HTMLElement;
    expect(line).toHaveTextContent(/40% cached · 1 turn · \S/);
  });
});

describe("SummaryBanner", () => {
  const banner = (summaryMeta: Message["summaryMeta"]) =>
    render(
      <SummaryBanner
        message={{ id: 2, role: "assistant", content: "The summary.", state: "done", summaryMeta }}
        collapsedRangeCount={0}
        summaryExpanded={false}
        onToggleExpand={() => {}}
        isSummarizing={false}
      />,
    );

  it("starts the caption with its first part when the model is not known", () => {
    banner({ costUsd: 0.5, promptTokens: 1200 });
    const caption = screen.getByText(/prompt tokens condensed/).closest("p") as HTMLElement;
    expect(caption.textContent).not.toMatch(/^\s*·/);
    expect(caption).toHaveTextContent(/^\S.* · 1,200 prompt tokens condensed$/);
  });

  it("names the model first, then the cost and the tokens", () => {
    banner({ model: "anthropic/claude-sonnet-4.5", costUsd: 0.5, promptTokens: 1200 });
    const caption = screen.getByText(/prompt tokens condensed/).closest("p") as HTMLElement;
    expect(caption).toHaveTextContent(/^Summarized by \S.* · \S.* · 1,200 prompt tokens condensed$/);
  });
});
