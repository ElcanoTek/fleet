import { createRef } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { ChatTranscript, type ChatTranscriptProps } from "./ChatTranscript";
import type { Approval, MemoryProposal, Message } from "./history";

// A card's answer lands on the card, wherever it is by then: a reload in the
// middle of a turn shows the turn's cards on the message before, and the
// turn's replay moves them to its own reply (transcriptCards.ts). An answer
// written to the message the card was rendered on would be lost.

vi.mock("@tanstack/react-virtual", () => ({
  useVirtualizer: (opts: { count: number; getItemKey: (i: number) => string | number }) => ({
    getVirtualItems: () =>
      Array.from({ length: opts.count }, (_, i) => ({ index: i, key: opts.getItemKey(i), start: i * 180, size: 180, end: (i + 1) * 180, lane: 0 })),
    getTotalSize: () => opts.count * 180,
    measureElement: () => {},
    scrollToIndex: () => {},
    getOffsetForIndex: () => [0, "start"],
  }),
}));

beforeEach(() => {
  vi.stubGlobal(
    "matchMedia",
    vi.fn(() => ({ matches: false, addEventListener: () => {}, removeEventListener: () => {}, addListener: () => {}, removeListener: () => {} })),
  );
  Element.prototype.scrollIntoView = vi.fn();
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

const noop = () => {};
const CONV = "7b0f4c3e-5d1a-4c2b-9e8f-0a1b2c3d4e5f";
const APPROVAL = "3c9e2a1b-8f7d-4e6c-b5a4-1d2e3f4a5b6c";

function props(messages: Message[], patchConvMessages: ChatTranscriptProps["patchConvMessages"]): ChatTranscriptProps {
  return {
    conversationRef: createRef<HTMLElement>(),
    streamEndRef: createRef<HTMLDivElement>(),
    promptRef: createRef<HTMLTextAreaElement>(),
    isLoadingHistory: false,
    isLockdown: false,
    messages,
    pills: [],
    activePillId: null,
    setActivePillId: noop,
    submitPrompt: noop,
    setPrompt: noop,
    isSummarizing: false,
    summarizeStartedAt: null,
    summarizeStream: "",
    summarizeError: null,
    summaryIndex: -1,
    summaryExpanded: false,
    setSummaryExpanded: noop,
    setConfirmSummarize: noop,
    showStats: false,
    crossfadingMessageIds: [],
    currentConvKey: CONV,
    realConvId: () => CONV,
    isStreaming: false,
    lastUserMessageId: 1,
    lastAssistantMessageId: 2,
    editLastUserSignal: null,
    selectedModel: "vendor/model",
    patchConvMessages,
    resendUserMessage: noop,
    resendBlocked: false,
    retryLastUserMessage: noop,
    regenerateLastAssistant: noop,
    savePromptFromMessage: noop,
    branchFromMessage: noop,
    loadMemories: noop,
    setSelectedModel: noop,
    modelCatalog: {
      setModelPickerOpen: noop,
      setModelSearchQuery: noop,
      loadRankedModels: async () => {},
      loadCatalogModels: async () => {},
    } as unknown as ChatTranscriptProps["modelCatalog"],
  };
}

const pending: Approval = {
  id: APPROVAL,
  tool: "mcp_pages_deploy_page",
  summary: { tool: "mcp_pages_deploy_page", args: [{ key: "slug", value: "q4" }] },
  status: "pending",
};
const proposal: MemoryProposal = { id: "mp-1", content: "deploys on Fridays", status: "pending" };

// The transcript the cards were rendered in, and the same conversation once
// the replay has moved both cards to the turn's reply (message 4).
const rendered: Message[] = [
  { id: 1, role: "user", content: "deploy q4", state: "done" },
  { id: 2, role: "assistant", content: "Needs your approval.", state: "done", approvals: [pending], memoryProposals: [proposal] },
];
const moved: Message[] = [
  { id: 1, role: "user", content: "deploy q4", state: "done" },
  { id: 2, role: "assistant", content: "Needs your approval.", state: "done" },
  { id: 3, role: "user", content: "make it q4", state: "done" },
  { id: 4, role: "assistant", content: "Approve it above.", state: "streaming", approvals: [pending], memoryProposals: [proposal] },
];

// answer renders the transcript, presses the card's button, and applies the
// update it wrote to the conversation as it is by then (moved).
async function answer(button: string): Promise<Message[]> {
  const patch = vi.fn<ChatTranscriptProps["patchConvMessages"]>();
  render(<ChatTranscript {...props(rendered, patch)} />);
  fireEvent.click(screen.getByRole("button", { name: button }));
  await waitFor(() => expect(patch).toHaveBeenCalledTimes(1));
  const [conv, update] = patch.mock.calls[0];
  expect(conv).toBe(CONV);
  return update(moved);
}

describe("a card answered after a reload's replay moved it", () => {
  it("keeps an approval's answer", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => Response.json({ status: "rejected", result_text: "Cancelled." })));
    const out = await answer("Cancel");
    expect(out[3].approvals).toMatchObject([{ id: APPROVAL, status: "rejected", resultText: "Cancelled." }]);
    expect(out[1]).toBe(moved[1]);
  });

  it("keeps a memory proposal's answer", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => new Response(null, { status: 204 })));
    const out = await answer("Skip");
    expect(out[3].memoryProposals).toMatchObject([{ id: "mp-1", status: "dismissed" }]);
    expect(out[1]).toBe(moved[1]);
  });
});
