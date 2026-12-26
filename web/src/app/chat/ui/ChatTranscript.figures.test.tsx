import { createRef } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import { ChatTranscript, type ChatTranscriptProps } from "./ChatTranscript";
import { parsePythonStream, type Message } from "./history";
import { WithheldFilesContext } from "./LockedFiles";
import { messageFigures } from "./MessageFigures";

// plt.show() / display(fig) figures are part of the reply: visible without
// "Show details", and drawn once whatever else shows or embeds them.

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

function props(messages: Message[], showStats: boolean): ChatTranscriptProps {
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
    showStats,
    crossfadingMessageIds: [],
    currentConvKey: CONV,
    realConvId: () => CONV,
    isStreaming: false,
    lastUserMessageId: 1,
    lastAssistantMessageId: 2,
    editLastUserSignal: null,
    selectedModel: "vendor/model",
    patchConvMessages: noop,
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

const FIG = "figures/fig-abc.png";
const SRC = `/api/conversations/${CONV}/workspace/${FIG}`;
const stream = (stdout = "") => parsePythonStream(JSON.stringify({ stdout, execution_time_ms: 12, image_files: [FIG] }));

function turn(content: string, over: Partial<Message> = {}): Message[] {
  return [
    { id: 1, role: "user", content: "plot it", state: "done" },
    { id: 2, role: "assistant", content, state: "done", pythonStreams: [stream("done")], ...over },
  ];
}

const sources = () => screen.queryAllByRole("img").map((i) => i.getAttribute("src")).filter((s) => s?.includes("/workspace/"));

describe("run_python figures in the transcript", () => {
  it("shows a figure with Show details off", () => {
    render(<ChatTranscript {...props(turn("Here is the trend."), false)} />);
    expect(sources()).toEqual([SRC]);
    expect(screen.queryByText(/python output/)).toBeNull();
  });

  it("shows it before the reply has any text", () => {
    render(<ChatTranscript {...props(turn("", { state: "thinking" }), false)} />);
    expect(sources()).toEqual([SRC]);
  });

  it("shows it once with Show details on, output expanded", () => {
    render(<ChatTranscript {...props(turn("Here is the trend."), true)} />);
    screen.getByRole("button", { name: /python output/ }).click();
    expect(sources()).toEqual([SRC]);
  });

  it.each([false, true])("does not repeat a figure the reply embeds (details %s)", async (details) => {
    render(<ChatTranscript {...props(turn(`The trend:\n\n![Trend](${FIG})`), details)} />);
    expect((await screen.findByAltText("Trend")).getAttribute("src")).toBe(SRC);
    expect(sources()).toEqual([SRC]);
  });

  it("names, and does not load, a figure a branch did not receive", () => {
    render(
      <WithheldFilesContext.Provider value={{ conversationId: CONV, withheld: new Set([FIG]) }}>
        <ChatTranscript {...props(turn("Here is the trend."), false)} />
      </WithheldFilesContext.Provider>,
    );
    expect(sources()).toEqual([]);
    expect(screen.getByTestId("locked-file").textContent).toContain("fig-abc.png");
  });
});

describe("messageFigures", () => {
  const hrefs = (md: string, files = [FIG]) => messageFigures([{ stdout: "", imageFiles: files }], md, CONV).map((f) => f.href);

  it("lists each file once", () => {
    expect(messageFigures([stream(), stream()], "", CONV)).toHaveLength(1);
  });

  it("matches the embedded path in any spelling", () => {
    expect(hrefs("![a](<figures/my fig.png>)", ["figures/my fig.png"])).toEqual([]);
    expect(hrefs("![a](figures/my%20fig.png \"t\")", ["figures/my fig.png"])).toEqual([]);
  });

  it("keeps a figure that is only linked, shown as code, escaped, or not the same path", () => {
    for (const md of [
      `[a](${FIG})`,
      `\`![a](${FIG})\``,
      `\`\`![a](${FIG})\`\``,
      `\`\`\`md\n![a](${FIG})\n\`\`\``,
      `    ![a](${FIG})`,
      `Example:\n\n    ![a](${FIG})`,
      `\t![a](${FIG})`,
      `\\![a](${FIG})`,
      `\\\\\\![a](${FIG})`,
      "![a](fig-abc.png)",
    ]) {
      expect(hrefs(md), md).toEqual([SRC]);
    }
    // Even number of backslashes escapes the backslash itself, so the image still renders.
    expect(hrefs(`\\\\![a](${FIG})`)).toEqual([]);
  });

  it("never draws a path outside the conversation's workspace", () => {
    expect(hrefs("", ["https://evil.example/x.png", "../../auth/x", "/etc/x.png"])).toEqual([]);
    expect(messageFigures([stream()], "", null)).toEqual([]);
  });
});
