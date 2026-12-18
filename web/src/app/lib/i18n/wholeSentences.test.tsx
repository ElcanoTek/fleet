import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";

// QA #2102: sentences were glued together from several translated pieces
// around values and elements ("Bento isn’t shared with Elcano, so “Q3” will
// stop being shared, along with 3 shared files" was five), so Spanish and
// Portuguese could neither reorder them nor make them agree. Each is one
// message now; these render the main families in each language and read the
// whole sentence, so a piece glued back on shows up as a wrong sentence. The
// chat's name is quoted in each language's marks («Q3» in Spanish and
// Portuguese), not in English quotes glued on in code.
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

function stubFetch(body: (url: string) => unknown) {
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => new Response(JSON.stringify(body(String(input))), { status: 200 })));
}

const describedText = (dialog: HTMLElement) =>
  document.getElementById(dialog.getAttribute("aria-describedby") ?? "")?.textContent ?? "";

const cases = {
  en: {
    moveTitle: "Move to Bento?",
    move: "Bento isn’t shared with Elcano, so “Q3” will stop being shared, along with 3 shared files. Teammates lose access, but their branches keep their copies.",
    archiveTitle: "Archive “Q3”?",
    archive: "Archiving stops sharing this chat with Elcano, along with its 1 shared file. Teammates who branched it keep their copies. If you unarchive it, it comes back as Only you.",
    owner: "Owner: sam@x.com. Only the owner can edit, share, or delete.",
    editHint: "↵Enter to send · Esc to cancel",
    failed: "Failed · 3 attempts",
    probe: "Gmail connected. 3 tools available; key verified.",
    email: "Not a valid email: \"ana@example\" — missing domain.",
    aggregator: "This endpoint is operated by Acme Hub — a platform that hosts access to other vendors' services, not the services themselves.",
    community: "This endpoint is operated by Acme Hub — not the vendor of the underlying service, and not your workspace.",
  },
  es: {
    moveTitle: "¿Mover a Bento?",
    move: "Bento no se comparte con Elcano, por lo que «Q3» dejará de compartirse, junto con 3 archivos compartidos. Tus compañeros perderán el acceso, pero sus ramas conservarán sus copias.",
    archiveTitle: "¿Archivar «Q3»?",
    archive: "Al archivar, este chat deja de compartirse con Elcano, junto con su archivo compartido. Los compañeros que crearon una rama conservan sus copias. Si lo desarchivas, volverá a ser Solo tú.",
    owner: "Propietario: sam@x.com. Solo el propietario puede editarlo, compartirlo o eliminarlo.",
    editHint: "↵Intro para enviar · Esc para cancelar",
    failed: "Fallido tras 3 intentos",
    probe: "Se ha conectado Gmail. 3 herramientas disponibles; clave verificada.",
    email: "Correo no válido: «ana@example» — falta el dominio.",
    aggregator: "Este punto de conexión lo opera Acme Hub, una plataforma que aloja el acceso a servicios de otros proveedores, no los servicios en sí.",
    community: "Este punto de conexión lo opera Acme Hub, que no es el proveedor del servicio subyacente ni tu espacio de trabajo.",
  },
  pt: {
    moveTitle: "Mover para Bento?",
    move: "Bento não é compartilhado com Elcano, por isso «Q3» deixará de ser compartilhado, juntamente com 3 arquivos compartilhados. Os colegas perdem o acesso, mas as suas ramificações mantêm as cópias.",
    archiveTitle: "Arquivar «Q3»?",
    archive: "Arquivar deixa de compartilhar este chat com Elcano, juntamente com o seu arquivo compartilhado. Os colegas que criaram uma ramificação mantêm as suas cópias. Se o desarquivar, volta a ser Apenas você.",
    owner: "Proprietário: sam@x.com. Só o proprietário pode editar, compartilhar ou excluir.",
    editHint: "↵Enter para enviar · Esc para cancelar",
    failed: "Falhou após 3 tentativas",
    probe: "Conexão a Gmail estabelecida. 3 ferramentas disponíveis; chave verificada.",
    email: "E-mail inválido: «ana@example» — falta o domínio.",
    aggregator: "Este ponto de conexão é operado por Acme Hub, uma plataforma que hospeda o acesso a serviços de outros fornecedores, não os próprios serviços.",
    community: "Este ponto de conexão é operado por Acme Hub, que não é o fornecedor do serviço subjacente nem a sua área de trabalho.",
  },
} as const;

describe.each(Object.entries(cases))("whole sentences in %s", (language, want) => {
  it("moves a team-shared chat out of its team's sight in one sentence", async () => {
    await inLanguage(language);
    stubFetch(() => ({ outputs: [], total: 3, shared_count: 3, team_visible: true }));
    const { MoveChatConfirmDialog } = await import("@/app/chat/ui/MoveChatConfirmDialog");
    render(
      <MoveChatConfirmDialog
        confirm={{ kind: "unshare-move", targetProjectName: "Bento", team: "Elcano", conversationId: "c1", chatTitle: "Q3" }}
        onCancel={() => {}}
        onConfirm={() => {}}
        onPinAndConfirm={() => {}}
      />,
    );
    const dialog = screen.getByRole("dialog", { name: want.moveTitle });
    await waitFor(() => expect(describedText(dialog).startsWith(want.move)).toBe(true));
  });

  it("archives a team-shared chat with its one shared file in one sentence", async () => {
    await inLanguage(language);
    stubFetch(() => ({ outputs: [], total: 1, shared_count: 1, team_visible: true }));
    const { SharedChatLossConfirmDialog } = await import("@/app/chat/ui/MoveChatConfirmDialog");
    render(
      <SharedChatLossConfirmDialog kind="archive" conversationId="c1" chatTitle="Q3" team="Elcano" onCancel={() => {}} onConfirm={() => {}} />,
    );
    const dialog = screen.getByRole("dialog", { name: want.archiveTitle });
    await waitFor(() => expect(describedText(dialog).startsWith(want.archive)).toBe(true));
  });

  it("names a project's owner in one sentence", async () => {
    await inLanguage(language);
    stubFetch((url) => (url.endsWith("/members") ? { members: ["sam@x.com"] } : {}));
    const { ProjectSettingsDialog } = await import("@/app/chat/ui/ProjectSettingsDialog");
    render(
      <ProjectSettingsDialog
        project={{ id: "kt", owner_email: "sam@x.com", name: "Knowertech", mcp_servers: [], created_at: 1, updated_at: 1 }}
        myTeam="Elcano"
        isAdmin={false}
        onClose={() => {}}
        onSave={async () => true}
        onTransfer={async () => null}
        onDelete={() => {}}
      />,
    );
    expect(screen.getByRole("dialog")).toHaveTextContent(want.owner);
  });

  it("hints the keys of an edit as two whole labels", async () => {
    await inLanguage(language);
    const { UserTurn } = await import("@/app/chat/ui/ChatTranscript");
    const { t } = await import("@/app/lib/i18n");
    render(
      <UserTurn
        message={{ id: 1, role: "user", content: "hello", state: "done" }}
        isLastUser
        isStreaming={false}
        editRequestSignal={0}
        onResend={() => {}}
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: t("Edit") }));
    expect(screen.getByText("↵").closest("kbd")?.parentElement?.textContent).toBe(want.editHint);
  });

  it("counts a failed tool's attempts in its status", async () => {
    await inLanguage(language);
    const { ToolStepCard } = await import("@/app/orchestrator/LogTimeline");
    render(
      <ToolStepCard
        tool={{ key: "k", step: 2, name: "bash", argsRaw: "{}", resultRaw: "boom", isError: true, repeats: 3 }}
        open={false}
        onToggle={() => {}}
      />,
    );
    expect(screen.getByText(want.failed)).toBeInTheDocument();
  });

  it("writes a connection's notice and an email error as whole sentences", async () => {
    await inLanguage(language);
    const { t } = await import("@/app/lib/i18n");
    const { withProbeNote } = await import("@/app/settings/connections/catalog");
    const { describeEmailError } = await import("@/app/shared/lib/validation");
    expect(withProbeNote(t("{0} connected.", ["Gmail"]), 3, true)).toBe(want.probe);
    expect(describeEmailError("ana@example")).toBe(want.email);
  });

  // The consent step names who runs an endpoint by the entry's provenance.
  // It once compared the translated badge with "Aggregator", so a Spanish or
  // Portuguese page always said an aggregator was not the vendor.
  it("says an aggregator hosts other vendors' services, and any other operator is neither vendor nor workspace", async () => {
    await inLanguage(language);
    const { operatorSentence } = await import("@/app/settings/connections/catalog");
    const aggregator = render(<p>{operatorSentence("third_party", <strong>Acme Hub</strong>)}</p>);
    expect(aggregator.container.textContent).toBe(want.aggregator);
    aggregator.unmount();
    const community = render(<p>{operatorSentence("community", <strong>Acme Hub</strong>)}</p>);
    expect(community.container.textContent).toBe(want.community);
  });
});
