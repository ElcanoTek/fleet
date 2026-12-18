import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";

// QA #2102: titles, names and queries reached Spanish and Portuguese pages
// in English quotes (“Q3”), which those languages write «Q3»: the share
// dialog's title, the approval card's "apply to every" choice, a log step's
// search, a chat's name in the download, transfer and upload messages. Code
// glued the quotes around the value, so no translation could change them.
// These render each place in each language and read its quote marks.
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  window.history.replaceState(null, "", "/");
  vi.resetModules();
});

async function inLanguage(language: string) {
  window.history.replaceState(null, "", `/?lang=${language}`);
  vi.resetModules();
}

const MB = 1024 * 1024;

const cases = {
  en: {
    quoted: "“Q3”",
    share: "Share “Draft client recap”",
    applyConnector: "Apply my choice to every Index Exchange “Execute plan” request in this chat",
    applyAction: "Apply my choice to every “Send email” request in this chat",
    logQuery: "“pacing review”",
    logSubject: "“TWCDaily”",
    chip: "“pacing review”",
    download: "“Nissan CPA forecast”",
    transfer: "Hand “Q3” to someone else. It becomes their chat as soon as you confirm.",
    uploadOne: "“big.mov” is 30.0 MB — over this server's 25.0 MB per-file upload limit, so it was not attached.",
    uploadMany: "2 files are over this server's 25.0 MB per-file upload limit and were not attached: “a.mov” and “b.mov”.",
  },
  es: {
    quoted: "«Q3»",
    share: "Compartir «Draft client recap»",
    applyConnector: "Aplicar mi elección a todas las solicitudes de Index Exchange «Execute plan» en este chat",
    applyAction: "Aplicar mi elección a todas las solicitudes de «Send email» en este chat",
    logQuery: "«pacing review»",
    logSubject: "«TWCDaily»",
    chip: "«pacing review»",
    download: "«Nissan CPA forecast»",
    transfer: "Entrega «Q3» a otra persona. Pasa a ser su chat en cuanto confirmes.",
    uploadOne: "«big.mov» ocupa 30,0 MB, más que el límite de 25,0 MB por archivo de este servidor, así que no se ha adjuntado.",
    uploadMany: "2 archivos superan el límite de 25,0 MB por archivo de este servidor y no se han adjuntado: «a.mov» y «b.mov».",
  },
  pt: {
    quoted: "«Q3»",
    share: "Compartilhar «Draft client recap»",
    applyConnector: "Aplicar a minha escolha a todos os pedidos de Index Exchange «Execute plan» neste chat",
    applyAction: "Aplicar a minha escolha a todos os pedidos de «Send email» neste chat",
    logQuery: "«pacing review»",
    logSubject: "«TWCDaily»",
    chip: "«pacing review»",
    download: "«Nissan CPA forecast»",
    transfer: "Entregue «Q3» a outra pessoa. Passa a ser o chat dela assim que confirmar.",
    uploadOne: "«big.mov» ocupa 30,0 MB, acima do limite de 25,0 MB por arquivo deste servidor, por isso não foi anexado.",
    uploadMany: "2 arquivos ultrapassam o limite de 25,0 MB por arquivo deste servidor e não foram anexados: «a.mov» e «b.mov».",
  },
} as const;

describe.each(Object.entries(cases))("quote marks in %s", (language, want) => {
  it("quotes a value no message holds in the language's own marks", async () => {
    await inLanguage(language);
    const { quoted } = await import("@/app/lib/i18n");
    expect(quoted("Q3")).toBe(want.quoted);
  });

  it("titles the share dialog with the chat's name in the language's quotes", async () => {
    await inLanguage(language);
    const { ShareDialog } = await import("@/app/chat/ui/ShareDialog");
    const { ChatToastProvider } = await import("@/app/chat/ui/ChatToasts");
    const done = async () => ({ team_visible: false, shared_files: 0, total_files: 0 });
    render(
      <ChatToastProvider>
        <ShareDialog
          conversation={{ id: "c1", title: "Draft client recap", persona: "victoria", model: "m", pinned: false, updated_at: 1 }}
          project={null}
          myTeam="Elcano"
          busy={false}
          copied={false}
          buildShareUrl={(token: string) => `https://fleet.example/shared/${token}`}
          onCreateLink={vi.fn()}
          onCopyLink={vi.fn()}
          onStopLink={vi.fn()}
          onShareWithTeam={done}
          onStopSharingWithTeam={done}
          onMoveAndShare={done}
          onCreateSharedProject={vi.fn()}
          onShareProjectFirst={vi.fn()}
          onManageInSources={vi.fn()}
          loadOutputs={async () => ({ outputs: [], total: 0, shared_count: 0, team_visible: false })}
          onClose={vi.fn()}
        />
      </ChatToastProvider>,
    );
    expect(screen.getByRole("heading", { level: 2 }).textContent).toBe(want.share);
  });

  it("names the tool an approval's choice covers in the language's quotes", async () => {
    await inLanguage(language);
    const { applyAllText } = await import("@/app/chat/ui/approvalToolLabel");
    expect(applyAllText({ connector: "Index Exchange", action: "Execute plan" })).toBe(want.applyConnector);
    expect(applyAllText({ action: "Send email" })).toBe(want.applyAction);
  });

  it("quotes a log step's search and subject in the language's marks", async () => {
    await inLanguage(language);
    const { toolCallSummary } = await import("@/app/orchestrator/logTimeline");
    expect(toolCallSummary("smart_search", { query: "pacing review" })).toBe(want.logQuery);
    expect(toolCallSummary("search_emails", { subject_contains: "TWCDaily" })).toBe(want.logSubject);
  });

  it("quotes a chat's search chip in the language's marks", async () => {
    await inLanguage(language);
    const { ToolChip } = await import("@/app/chat/ui/ToolChips");
    render(
      <ToolChip
        tc={{ id: "call_1", name: "smart_search", input: JSON.stringify({ query: "pacing review" }), state: "done" }}
        taskTrackerDisplay={null}
      />,
    );
    fireEvent.click(screen.getByRole("button"));
    expect(screen.getByText(want.chip)).toBeInTheDocument();
  });

  it("quotes the chat a download, a transfer and an upload name", async () => {
    await inLanguage(language);
    const { DownloadChatDialog } = await import("@/app/chat/ui/DownloadChatDialog");
    const download = render(<DownloadChatDialog conversationTitle="Nissan CPA forecast" onDownload={vi.fn()} onClose={vi.fn()} />);
    expect(screen.getByText(want.download)).toBeInTheDocument();
    download.unmount();

    const { TransferChatDialog } = await import("@/app/chat/ui/TransferChatDialog");
    render(<TransferChatDialog conversationId="c1" title="Q3" onClose={() => {}} onTransferred={() => {}} />);
    const dialog = screen.getByRole("dialog");
    expect(dialog).toHaveTextContent(want.transfer);

    const { screenFilesForUpload } = await import("@/app/lib/uploadLimits");
    expect(screenFilesForUpload([{ name: "big.mov", size: 30 * MB }], 25 * MB).error).toBe(want.uploadOne);
    expect(screenFilesForUpload([{ name: "a.mov", size: 30 * MB }, { name: "b.mov", size: 40 * MB }], 25 * MB).error).toBe(want.uploadMany);
  });
});
