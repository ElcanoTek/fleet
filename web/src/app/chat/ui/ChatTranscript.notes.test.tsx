import { createRef } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import type { ChatTranscriptProps } from "./ChatTranscript";
import type { Message } from "./history";

// The transcript's notes under a reply (a retry, a nearly full context, a
// summary that made room) are whole messages, each read in the interface
// language from the rendered transcript (QA #2102: they were pieces, "Older
// context was summarized to make room" + " ({0} earlier messages).").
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
  window.history.replaceState(null, "", "/");
  vi.resetModules();
});

const noop = () => {};

function props(messages: Message[], over: Partial<ChatTranscriptProps> = {}): ChatTranscriptProps {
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
    currentConvKey: "c1",
    realConvId: () => "c1",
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
    ...over,
  };
}

const user: Message = { id: 1, role: "user", content: "hello", state: "done" };
const reply = (over: Partial<Message>): Message => ({ id: 2, role: "assistant", content: "Working on it.", state: "streaming", ...over });

describe.each([
  [
    "en",
    "Retrying (HTTP 503)…",
    "Conversation is 82% full — summarize earlier messages or start a new session for complex tasks.",
    "summarize earlier messages",
    ["Older context was summarized to make room (1 earlier message).", "Older context was summarized to make room (4 earlier messages)."],
  ],
  [
    "es",
    "Reintentando (HTTP 503)…",
    "La conversación está al 82% de su capacidad: resume los mensajes anteriores o inicia una nueva sesión para tareas complejas.",
    "resume los mensajes anteriores",
    ["Se ha resumido el contexto anterior para hacer espacio (1 mensaje anterior).", "Se ha resumido el contexto anterior para hacer espacio (4 mensajes anteriores)."],
  ],
  [
    "pt",
    "Tentando novamente (HTTP 503)…",
    "A conversa está a 82% da capacidade — resuma as mensagens anteriores ou inicie uma nova sessão para tarefas complexas.",
    "resuma as mensagens anteriores",
    ["O contexto anterior foi resumido para libertar espaço (1 mensagem anterior).", "O contexto anterior foi resumido para libertar espaço (4 mensagens anteriores)."],
  ],
] as const)("the transcript's notes in %s", (language, retrying, pressure, summarize, compacted) => {
  async function transcript(messages: Message[]) {
    window.history.replaceState(null, "", `/?lang=${language}`);
    vi.resetModules();
    const { ChatTranscript } = await import("./ChatTranscript");
    return render(<ChatTranscript {...props(messages)} />);
  }

  it("says a retry, a nearly full context and its summarize button in whole sentences", async () => {
    const view = await transcript([
      user,
      reply({
        retrying: { statusCode: 503, title: "", message: "", delayMs: 0 },
        contextPressure: { usedTokens: 82_000, windowSize: 100_000, pct: 0.82 },
      }),
    ]);
    expect(screen.getByText(retrying)).toBeInTheDocument();
    const note = screen.getByRole("button", { name: summarize }).parentElement;
    expect(note?.textContent).toBe(pressure);
    view.unmount();
  });

  it("says when a patrol run saved notes for the next one", async () => {
    const note = "Notes saved for the next run. If it starts after more than an hour, it reads them instead of the whole chat. To turn this off, edit the patrol.";
    await transcript([user, reply({ state: "done", carryForward: true })]);
    const { t } = await import("@/app/lib/i18n");
    expect(t(note) === note).toBe(language === "en");
    expect(screen.getByText(t(note))).toBeInTheDocument();
  });

  it("counts the earlier messages a summary made room from", async () => {
    for (const [removedTurns, sentence] of [[1, compacted[0]], [4, compacted[1]]] as const) {
      const view = await transcript([user, reply({ state: "done", contextCompacted: { removedTurns, summaryTokens: 900 } })]);
      expect(screen.getByText(sentence)).toBeInTheDocument();
      view.unmount();
    }
  });
});
