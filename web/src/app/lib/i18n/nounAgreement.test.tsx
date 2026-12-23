import { readFileSync } from "node:fs";
import { join } from "node:path";
import { afterEach, describe, expect, it, vi } from "vitest";
import { useEffect } from "react";
import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import type { AdminPatrol } from "@/app/settings/admin/chats/api";
import type { Task } from "@/app/shared/lib/orchestratorApi";
import { translate } from ".";

// QA #2102 (FU-39): a word that describes a thing takes the thing's gender
// and number in Spanish and Portuguese. Admin → Chats showed a patrol
// ("patrulla", "patrulha") as "ACTIVO" / "ATIVO" because its badge used the
// tasks' state words, and the same shared words called a task "programado",
// a run "detenido", a skill "Activos", a persona "Predeterminada" and a list
// of archived chats "Archivado". Each place now names its thing after the
// "\u0004" context mark (lib/i18n), the catalogs translate each pair, and
// English is unchanged. These pin the words in every interface language;
// tools/check-localizations.cjs keeps a word the catalogs translate per noun
// from being used without one, and checks each pair against the noun's
// gender (its NOUNS).
afterEach(() => {
  cleanup();
  window.history.replaceState({}, "", "/");
  vi.resetModules();
});

const LANGUAGES = ["en", "es", "pt"] as const;
type TestedLanguage = (typeof LANGUAGES)[number];
type Words = Record<TestedLanguage, string>;

async function inLanguage(lang: TestedLanguage) {
  window.history.replaceState({}, "", `/?lang=${lang}`);
  vi.resetModules();
  return {
    status: await import("@/app/shared/ui/StatusChip"),
    task: await import("@/app/orchestrator/taskDisplay"),
    table: await import("@/app/orchestrator/TasksTable"),
    patrol: await import("@/app/settings/admin/chats/PatrolPanel"),
    scopes: await import("@/app/chat/ui/conversationOrganization"),
    sidebar: await import("@/app/shared/sidebar/layout"),
    owned: await import("./ownedLabels"),
    fetch: await import("@/test/fetch"),
    account: await import("@/app/shared/lib/account"),
  };
}

const TASK_STATES: [string, Words][] = [
  ["scheduled", { en: "scheduled", es: "programada", pt: "agendada" }],
  ["leased", { en: "leased", es: "reservada", pt: "reservada" }],
  ["cancelled", { en: "cancelled", es: "cancelada", pt: "cancelada" }],
  ["dead_lettered", { en: "dead_lettered", es: "apartada por fallos repetidos", pt: "suspensa por falhas repetidas" }],
  ["blocked", { en: "blocked", es: "bloqueada", pt: "bloqueada" }],
  // "unknown" is the status that is unknown ("estado desconocido"), not
  // the task, so it keeps the status's word.
  ["unknown", { en: "unknown", es: "desconocido", pt: "desconhecido" }],
  ["pending", { en: "pending", es: "pendiente", pt: "pendente" }],
];
const RUN_STATES: [string, Words][] = [
  ["leased", { en: "leased", es: "reservada", pt: "reservada" }],
  ["succeeded", { en: "succeeded", es: "completada", pt: "concluída" }],
  ["failed", { en: "failed", es: "fallida", pt: "com falha" }],
  ["stopped", { en: "stopped", es: "detenida", pt: "parada" }],
  ["sleeping", { en: "sleeping", es: "en espera", pt: "em espera" }],
];
const PATROL_STATES: [string, Words][] = [
  ["active", { en: "active", es: "activa", pt: "ativa" }],
  ["paused", { en: "paused", es: "en pausa", pt: "em pausa" }],
  ["completed", { en: "completed", es: "completada", pt: "concluída" }],
  ["cancelled", { en: "cancelled", es: "cancelada", pt: "cancelada" }],
];

const PATROL: AdminPatrol = {
  id: "p1",
  title: "Morning sweep",
  prompt: "Check the inbox.",
  prompt_sha256: "abc",
  cron: "30 6 * * 1-5",
  timezone: "UTC",
  status: "active",
  next_run_at: 1_900_000_000,
  user_email: "owner@example.com",
  fire_in_flight: false,
  def_version: 1,
};

describe.each(LANGUAGES)("%s", (lang) => {
  it("names a task's, a run's and a patrol's state in words that agree with each", async () => {
    const { status } = await inLanguage(lang);
    expect(TASK_STATES.map(([s]) => status.runStateLabel(s, "task"))).toEqual(TASK_STATES.map(([, w]) => w[lang]));
    expect(RUN_STATES.map(([s]) => status.runStateLabel(s, "run"))).toEqual(RUN_STATES.map(([, w]) => w[lang]));
    expect(PATROL_STATES.map(([s]) => status.runStateLabel(s, "patrol"))).toEqual(PATROL_STATES.map(([, w]) => w[lang]));
  });

  it("shows an administrator a patrol's status as a patrol's (Admin → Chats)", async () => {
    const { patrol } = await inLanguage(lang);
    for (const [state, words] of PATROL_STATES) {
      render(<patrol.PatrolPanel patrol={{ ...PATROL, status: state }} onDone={() => {}} />);
      expect(screen.getByText(words[lang])).toBeTruthy();
      cleanup();
    }
  });

  it("badges a task's status, and offers the status filter, as a task's", async () => {
    const { task, table } = await inLanguage(lang);
    for (const [state, words] of TASK_STATES) {
      if (state === "blocked") continue;
      const shown = render(<task.TaskStatusBadge task={{ id: "t1", prompt: "Count the rows", status: state } as Task} />);
      expect(shown.container.textContent).toBe(words[lang]);
      cleanup();
    }
    const blocked = render(<task.TaskStatusBadge task={{ id: "t1", prompt: "x", status: "success", run_outcome: "blocked", run_outcome_detail: "source down" } as Task} />);
    expect(blocked.container.textContent).toBe(TASK_STATES.find(([s]) => s === "blocked")![1][lang]);
    cleanup();
    render(
      <table.TasksTable
        tasks={[]}
        total={0}
        page={1}
        pageSize={20}
        filters={{ status: "", query: "", completedToday: false, completedStatus: "", createdBy: "", tags: [] }}
        onFilters={() => {}}
        onPage={() => {}}
        onPageSize={() => {}}
        onOpenLogs={() => {}}
      />,
    );
    const options = [...(document.getElementById("taskStatusFilter") as HTMLSelectElement).options];
    const optionText = (value: string) => options.find((o) => o.value === value)?.textContent;
    for (const state of ["scheduled", "leased", "cancelled", "dead_lettered"]) {
      expect(optionText(state)).toBe(TASK_STATES.find(([s]) => s === state)![1][lang]);
    }
    // "All" statuses, and tasks by "All" creators: "Todos" (estados, creadores).
    const all: Words = { en: "All", es: "Todos", pt: "Todos" };
    expect(optionText("")).toBe(all[lang]);
    const creators = [...(document.getElementById("createdByFilter") as HTMLSelectElement).options];
    expect(creators.find((o) => o.value === "")?.textContent).toBe(all[lang]);
  });

  it("names a list of chats, and the sidebar's list of pinned items, in the plural", async () => {
    const { scopes, sidebar } = await inLanguage(lang);
    const shared: Words = { en: "Shared", es: "Compartidos", pt: "Compartilhados" };
    expect(scopes.CHAT_SCOPES.find((s) => s.value === "shared")?.label).toBe(shared[lang]);
    const all: Words = { en: "All", es: "Todos", pt: "Todos" };
    const mine: Words = { en: "Mine", es: "Míos", pt: "Meus" };
    expect(scopes.CHAT_SCOPES.find((s) => s.value === "all")?.label).toBe(all[lang]);
    expect(scopes.CHAT_SCOPES.find((s) => s.value === "mine")?.label).toBe(mine[lang]);
    const pinned: Words = { en: "Pinned", es: "Fijados", pt: "Fixados" };
    expect(sidebar.sectionName("pinned")).toBe(pinned[lang]);
  });

  it("badges a personal skill as a skill's state (Settings → Skills)", async () => {
    const { fetch, account } = await inLanguage(lang);
    account._resetMeForTests();
    vi.stubGlobal("fetch", vi.fn(async (url: string) => fetch.jsonResponse(url.startsWith("/api/user-skills")
      ? { skills: [
        { id: "u1", name: "weekly-digest", description: "", body: "", status: "active" },
        { id: "u2", name: "old-report", description: "", body: "", status: "disabled" },
      ] }
      : { skills: [] })));
    const { default: SkillsPage } = await import("@/app/settings/skills/page");
    render(<SkillsPage />);
    const active: Words = { en: "Active", es: "Activa", pt: "Ativa" };
    const disabled: Words = { en: "Disabled", es: "Desactivada", pt: "Desativada" };
    expect(within(await screen.findByTestId("skill-row-weekly-digest")).getByText(active[lang])).toBeTruthy();
    expect(within(screen.getByTestId("skill-row-old-report")).getByText(disabled[lang])).toBeTruthy();
  });

  it("filters the memory manager's memories with words that agree with them, \"All\" too", async () => {
    await inLanguage(lang);
    vi.stubGlobal("fetch", vi.fn(async () => Response.json({
      memories: [{ id: "m1", content: "Deal names may contain typos.", source: "manual", kind: "fact", created_at: 1, updated_at: 1 }],
    })));
    const { MemoryManagerDialog } = await import("@/app/chat/ui/MemoryManagerDialog");
    const { useChatMemories } = await import("@/app/chat/ui/useChatMemories");
    function Harness() {
      const mem = useChatMemories();
      const { openMemoryManager } = mem;
      useEffect(() => {
        openMemoryManager();
        // Mount-once: open the manager as the composer's Memories item does.
        // eslint-disable-next-line react-hooks/exhaustive-deps
      }, []);
      return mem.memoryManagerOpen ? (
        <MemoryManagerDialog
          mem={mem}
          activeMemoryView={mem.memoryView}
          activeProjectForMemory={null}
          activeProjectOwner=""
          teamSharedProjects={[]}
          userEmail="me@example.com"
        />
      ) : null;
    }
    render(<Harness />);
    const filters = await screen.findByRole("group", { name: translate(lang, "Filter memories") });
    const words: Record<TestedLanguage, string[]> = {
      en: ["All active 1", "Always included 0", "Matched by relevance 0", "Expired 0", "Retired 0"],
      es: ["Todos los activos 1", "Siempre incluidos 0", "Elegidos por relevancia 0", "Caducados 0", "Retirados 0"],
      pt: ["Todas as ativas 1", "Sempre incluídas 0", "Escolhidas por relevância 0", "Expiradas 0", "Retiradas 0"],
    };
    expect(within(filters).getAllByRole("button").map((b) => b.textContent)).toEqual(words[lang]);
  });

  it("badges a memory as a memory's state (Settings → Memories)", async () => {
    await inLanguage(lang);
    const memories = [
      { id: "m1", content: "Deal names may contain typos.", source: "manual", pinned: true, expired: true, created_at: 1700000000, updated_at: 1700000000 },
      { id: "m2", content: "Old rule.", source: "proposed", pinned: false, retired_at: 1700000500, created_at: 1700000000, updated_at: 1700000000 },
    ];
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url === "/api/memories") return new Response(JSON.stringify({ memories }), { status: 200 });
      if (url === "/api/projects") return new Response(JSON.stringify({ projects: [] }), { status: 200 });
      return new Response(JSON.stringify({}), { status: 200 });
    }));
    const { default: MemoriesPage } = await import("@/app/settings/memories/page");
    render(<MemoriesPage />);
    const pinned: Words = { en: "Pinned", es: "Fijado", pt: "Fixada" };
    const proposed: Words = { en: "Proposed", es: "Propuesto", pt: "Proposta" };
    const retired: Words = { en: "Retired", es: "Retirado", pt: "Retirada" };
    const expired: Words = { en: "Expired", es: "Caducado", pt: "Expirada" };
    const filter = async (key: string) =>
      fireEvent.click(await screen.findByRole("button", { name: `${translate(lang, `${key}\u0004memories`)} 1` }));
    await filter("Expired");
    const [row] = await screen.findAllByTestId("memory-row");
    expect(within(row).getByText(pinned[lang])).toBeTruthy();
    expect(within(row).getByTitle(pinned[lang])).toBeTruthy();
    expect(within(row).getByText(expired[lang])).toBeTruthy();
    await filter("Retired");
    const [retiredRow] = await screen.findAllByTestId("memory-row");
    expect(within(retiredRow).getByText(retired[lang])).toBeTruthy();
    // A suggestion retired without being saved.
    expect(within(retiredRow).getByText(proposed[lang])).toBeTruthy();
  });
});

// Every place that shows such a word, with the noun it names and its words
// in each language. A place that loses its noun (or never had one) fails
// here as well as in the source check.
const SITES: { file: string; key: string; count: number; words: Words }[] = [
  { file: "app/analytics/page.tsx", key: " · custom\u0004limit", count: 1, words: { en: " · custom", es: " · personalizado", pt: " · personalizado" } },
  { file: "app/analytics/page.tsx", key: "Billed\u0004tokens", count: 2, words: { en: "Billed", es: "Facturados", pt: "Faturados" } },
  { file: "app/chat/ui/ApprovalCards.tsx", key: "Dark\u0004theme", count: 1, words: { en: "Dark", es: "Oscuro", pt: "Escuro" } },
  { file: "app/chat/ui/ApprovalCards.tsx", key: "Light\u0004theme", count: 1, words: { en: "Light", es: "Claro", pt: "Claro" } },
  { file: "app/chat/ui/ApprovalCards.tsx", key: "inline\u0004attachment", count: 1, words: { en: "inline", es: "integrado", pt: "incorporado" } },
  { file: "app/chat/ui/ApprovalModesInfoModal.tsx", key: "Autonomous\u0004mode", count: 1, words: { en: "Autonomous", es: "Autónomo", pt: "Autônomo" } },
  { file: "app/chat/ui/ApprovalResultCard.tsx", key: "Not run\u0004record", count: 1, words: { en: "Not run", es: "No ejecutado", pt: "Não executado" } },
  { file: "app/chat/ui/ChatChips.tsx", key: "stopped\u0004turn", count: 2, words: { en: "stopped", es: "detenido", pt: "parado" } },
  { file: "app/chat/ui/ChatChips.tsx", key: "tested\u0004model", count: 1, words: { en: "tested", es: "probado", pt: "testado" } },
  { file: "app/chat/ui/Composer.tsx", key: "Autonomous\u0004mode", count: 2, words: { en: "Autonomous", es: "Autónomo", pt: "Autônomo" } },
  { file: "app/chat/ui/Composer.tsx", key: "Shared\u0004chat", count: 1, words: { en: "Shared", es: "Compartido", pt: "Compartilhado" } },
  { file: "app/chat/ui/Composer.tsx", key: "Yours\u0004personas", count: 1, words: { en: "Yours", es: "Tuyos", pt: "Os seus" } },
  { file: "app/chat/ui/Composer.tsx", key: "recommended\u0004model", count: 1, words: { en: "recommended", es: "recomendado", pt: "recomendado" } },
  { file: "app/chat/ui/ConversationSidebar.tsx", key: "Archived\u0004chat", count: 1, words: { en: "Archived", es: "Archivado", pt: "Arquivado" } },
  { file: "app/chat/ui/ConversationSidebar.tsx", key: "Archived\u0004conversations", count: 2, words: { en: "Archived", es: "Archivadas", pt: "Arquivadas" } },
  { file: "app/chat/ui/ConversationSidebar.tsx", key: "Pinned\u0004items", count: 2, words: { en: "Pinned", es: "Fijados", pt: "Fixados" } },
  { file: "app/chat/ui/OutputShareMarkers.tsx", key: "Shared\u0004file", count: 1, words: { en: "Shared", es: "Compartido", pt: "Compartilhado" } },
  { file: "app/chat/ui/PatrolBanner.tsx", key: "Autonomous\u0004mode", count: 1, words: { en: "Autonomous", es: "Autónomo", pt: "Autônomo" } },
  { file: "app/chat/ui/PatrolsDialog.tsx", key: "Custom\u0004schedule", count: 2, words: { en: "Custom", es: "Personalizado", pt: "Personalizado" } },
  { file: "app/chat/ui/ProjectHome.tsx", key: " · retired\u0004learning", count: 1, words: { en: " · retired", es: " · retirado", pt: " · retirada" } },
  { file: "app/chat/ui/ProjectHome.tsx", key: "Pinned\u0004learning", count: 2, words: { en: "Pinned", es: "Fijado", pt: "Fixada" } },
  { file: "app/chat/ui/ProjectSources.tsx", key: "· Shared\u0004file", count: 1, words: { en: "· Shared", es: "· Compartido", pt: "· Compartilhado" } },
  { file: "app/chat/ui/ShareDialog.tsx", key: "Active\u0004multiplayer", count: 1, words: { en: "Active", es: "Activo", pt: "Ativo" } },
  { file: "app/chat/ui/ToolChips.tsx", key: "· not run\u0004call", count: 1, words: { en: "· not run", es: "· no ejecutada", pt: "· não executada" } },
  { file: "app/chat/ui/ToolsLibrary.tsx", key: "All\u0004categories", count: 1, words: { en: "All", es: "Todas", pt: "Todas" } },
  { file: "app/chat/ui/ToolsPickerParts.tsx", key: "Default\u0004seat", count: 2, words: { en: "Default", es: "Predeterminada", pt: "Padrão" } },
  { file: "app/chat/ui/conversationOrganization.ts", key: "All\u0004chats", count: 1, words: { en: "All", es: "Todos", pt: "Todos" } },
  { file: "app/chat/ui/conversationOrganization.ts", key: "Mine\u0004chats", count: 1, words: { en: "Mine", es: "Míos", pt: "Meus" } },
  { file: "app/chat/ui/conversationOrganization.ts", key: "Shared\u0004chats", count: 1, words: { en: "Shared", es: "Compartidos", pt: "Compartilhados" } },
  { file: "app/chat/ui/dashboard/DashboardView.tsx", key: "archived\u0004panel", count: 1, words: { en: "archived", es: "archivado", pt: "arquivado" } },
  { file: "app/chat/ui/genui/GenerativeCard.tsx", key: "None\u0004item", count: 1, words: { en: "None", es: "Ninguno", pt: "Nenhum" } },
  { file: "app/chat/ui/genui/GenerativeCard.tsx", key: "none\u0004value", count: 1, words: { en: "none", es: "ninguno", pt: "nenhum" } },
  { file: "app/launchpad/PatrolLaunchpad.tsx", key: "Autonomous\u0004mode", count: 1, words: { en: "Autonomous", es: "Autónomo", pt: "Autônomo" } },
  { file: "app/launchpad/PatrolLaunchpad.tsx", key: "Next\u0004step", count: 1, words: { en: "Next", es: "Siguiente", pt: "Próximo" } },
  { file: "app/launchpad/launchpadModel.ts", key: "Autonomous\u0004mode", count: 1, words: { en: "Autonomous", es: "Autónomo", pt: "Autônomo" } },
  { file: "app/lib/i18n/ownedLabels.ts", key: "light\u0004user", count: 1, words: { en: "light", es: "ocasional", pt: "ocasional" } },
  { file: "app/lib/i18n/ownedLabels.ts", key: "ok\u0004budget", count: 1, words: { en: "ok", es: "correcto", pt: "correto" } },
  { file: "app/orchestrator/LogTimeline.tsx", key: "Failed\u0004step", count: 1, words: { en: "Failed", es: "Fallido", pt: "Falhou" } },
  { file: "app/orchestrator/LogTimeline.tsx", key: "Not run\u0004step", count: 1, words: { en: "Not run", es: "No ejecutado", pt: "Não executado" } },
  { file: "app/orchestrator/LogTimeline.tsx", key: "ok\u0004step", count: 1, words: { en: "ok", es: "correcto", pt: "correto" } },
  { file: "app/orchestrator/LogViewer.tsx", key: "Blocked\u0004reason", count: 1, words: { en: "Blocked", es: "Motivo del bloqueo", pt: "Motivo do bloqueio" } },
  { file: "app/orchestrator/TaskCreateModal.tsx", key: "default\u0004value", count: 4, words: { en: "default", es: "predeterminado", pt: "padrão" } },
  { file: "app/orchestrator/TaskCreateModal.tsx", key: "none\u0004duration", count: 1, words: { en: "none", es: "ninguna", pt: "nenhuma" } },
  { file: "app/orchestrator/TasksTable.tsx", key: "All\u0004creators", count: 1, words: { en: "All", es: "Todos", pt: "Todos" } },
  { file: "app/orchestrator/TasksTable.tsx", key: "All\u0004statuses", count: 1, words: { en: "All", es: "Todos", pt: "Todos" } },
  { file: "app/orchestrator/TasksTable.tsx", key: "All\u0004tags", count: 1, words: { en: "All", es: "Todas", pt: "Todas" } },
  { file: "app/orchestrator/TasksTable.tsx", key: "None\u0004log", count: 1, words: { en: "None", es: "Ninguno", pt: "Nenhum" } },
  { file: "app/orchestrator/TasksTable.tsx", key: "Next\u0004page", count: 1, words: { en: "Next", es: "Siguiente", pt: "Próxima" } },
  { file: "app/orchestrator/TasksTable.tsx", key: "Previous\u0004page", count: 1, words: { en: "Previous", es: "Anterior", pt: "Anterior" } },
  { file: "app/settings/admin/chats/ChatDetail.tsx", key: "archived\u0004chat", count: 1, words: { en: "archived", es: "archivado", pt: "arquivado" } },
  { file: "app/settings/admin/chats/api.ts", key: "Autonomous\u0004mode", count: 1, words: { en: "Autonomous", es: "Autónomo", pt: "Autônomo" } },
  { file: "app/settings/admin/chats/page.tsx", key: "Archived\u0004chats", count: 1, words: { en: "Archived", es: "Archivados", pt: "Arquivados" } },
  { file: "app/settings/admin/doctor/page.tsx", key: "ok\u0004check", count: 1, words: { en: "ok", es: "correcta", pt: "correta" } },
  { file: "app/settings/admin/doctor/page.tsx", key: "skipped\u0004check", count: 1, words: { en: "skipped", es: "omitida", pt: "ignorada" } },
  { file: "app/settings/admin/features/page.tsx", key: "Overridden\u0004value", count: 1, words: { en: "Overridden", es: "Personalizado", pt: "Personalizado" } },
  { file: "app/settings/admin/providers/page.tsx", key: " · disabled\u0004provider", count: 1, words: { en: " · disabled", es: " · desactivado", pt: " · desativado" } },
  { file: "app/settings/admin/server/StoragePanel.tsx", key: "· pinned\u0004conversation", count: 1, words: { en: "· pinned", es: "· fijada", pt: "· fixada" } },
  { file: "app/settings/admin/server/page.tsx", key: "limited\u0004resources", count: 1, words: { en: "limited", es: "limitados", pt: "limitados" } },
  { file: "app/settings/admin/sweep/page.tsx", key: "All\u0004types", count: 1, words: { en: "All", es: "Todos", pt: "Todos" } },
  { file: "app/settings/admin/users/page.tsx", key: "None\u0004access", count: 1, words: { en: "None", es: "Ninguno", pt: "Nenhum" } },
  { file: "app/settings/connections/page.tsx", key: "All\u0004connectors", count: 1, words: { en: "All", es: "Todos", pt: "Todos" } },
  { file: "app/settings/connections/page.tsx", key: "Connected\u0004seat", count: 1, words: { en: "Connected", es: "Conectada", pt: "Conectada" } },
  { file: "app/settings/connections/page.tsx", key: "Default\u0004seat", count: 1, words: { en: "Default", es: "Predeterminada", pt: "Padrão" } },
  { file: "app/settings/connections/page.tsx", key: "Recommended\u0004connector", count: 1, words: { en: "Recommended", es: "Recomendado", pt: "Recomendado" } },
  { file: "app/settings/page.tsx", key: "Dark\u0004theme", count: 1, words: { en: "Dark", es: "Oscuro", pt: "Escuro" } },
  { file: "app/settings/page.tsx", key: "Light\u0004theme", count: 1, words: { en: "Light", es: "Claro", pt: "Claro" } },
  { file: "app/settings/personas/page.tsx", key: "Default\u0004persona", count: 1, words: { en: "Default", es: "Predeterminado", pt: "Padrão" } },
  { file: "app/settings/prompts/page.tsx", key: "All\u0004prompts", count: 1, words: { en: "All", es: "Todas", pt: "Todas" } },
  { file: "app/settings/prompts/page.tsx", key: "Private\u0004prompt", count: 1, words: { en: "Private", es: "Privada", pt: "Privada" } },
  { file: "app/settings/prompts/page.tsx", key: "Yours\u0004prompts", count: 1, words: { en: "Yours", es: "Tuyas", pt: "As suas" } },
  { file: "app/settings/skills/page.tsx", key: "Active\u0004skill", count: 1, words: { en: "Active", es: "Activa", pt: "Ativa" } },
  { file: "app/settings/skills/page.tsx", key: "Disabled\u0004skill", count: 1, words: { en: "Disabled", es: "Desactivada", pt: "Desativada" } },
  { file: "app/shared/memories/MemoryOverview.tsx", key: "All active\u0004memories", count: 1, words: { en: "All active", es: "Todos los activos", pt: "Todas as ativas" } },
  { file: "app/shared/memories/MemoryOverview.tsx", key: "Always included\u0004memories", count: 1, words: { en: "Always included", es: "Siempre incluidos", pt: "Sempre incluídas" } },
  { file: "app/shared/memories/MemoryOverview.tsx", key: "Expired\u0004memories", count: 1, words: { en: "Expired", es: "Caducados", pt: "Expiradas" } },
  { file: "app/shared/memories/MemoryOverview.tsx", key: "Matched by relevance\u0004memories", count: 1, words: { en: "Matched by relevance", es: "Elegidos por relevancia", pt: "Escolhidas por relevância" } },
  { file: "app/shared/memories/MemoryOverview.tsx", key: "Retired\u0004memories", count: 1, words: { en: "Retired", es: "Retirados", pt: "Retiradas" } },
  { file: "app/shared/memories/MemoryRow.tsx", key: "Expired\u0004memory", count: 1, words: { en: "Expired", es: "Caducado", pt: "Expirada" } },
  { file: "app/shared/memories/MemoryRow.tsx", key: "Pinned\u0004memory", count: 2, words: { en: "Pinned", es: "Fijado", pt: "Fixada" } },
  { file: "app/shared/memories/MemoryRow.tsx", key: "Proposed\u0004memory", count: 1, words: { en: "Proposed", es: "Propuesto", pt: "Proposta" } },
  { file: "app/shared/memories/MemoryRow.tsx", key: "Retired\u0004memory", count: 1, words: { en: "Retired", es: "Retirado", pt: "Retirada" } },
  { file: "app/shared/sidebar/SidebarEditor.tsx", key: "Archived\u0004chat", count: 1, words: { en: "Archived", es: "Archivado", pt: "Arquivado" } },
  { file: "app/shared/sidebar/SidebarEditor.tsx", key: "Comfortable\u0004density", count: 1, words: { en: "Comfortable", es: "Cómoda", pt: "Confortável" } },
  { file: "app/shared/sidebar/SidebarEditor.tsx", key: "Compact\u0004density", count: 1, words: { en: "Compact", es: "Compacta", pt: "Compacta" } },
  { file: "app/shared/sidebar/SidebarEditor.tsx", key: "Default\u0004icon", count: 1, words: { en: "Default", es: "Predeterminado", pt: "Padrão" } },
  { file: "app/shared/sidebar/SidebarEditor.tsx", key: "Hidden\u0004chats", count: 1, words: { en: "Hidden", es: "Ocultos", pt: "Ocultos" } },
  { file: "app/shared/sidebar/SidebarEditor.tsx", key: "Hidden\u0004item", count: 1, words: { en: "Hidden", es: "Oculto", pt: "Oculto" } },
  { file: "app/shared/sidebar/SidebarEditor.tsx", key: "Pinned\u0004items", count: 1, words: { en: "Pinned", es: "Fijados", pt: "Fixados" } },
  { file: "app/shared/sidebar/layout.ts", key: "Pinned\u0004items", count: 1, words: { en: "Pinned", es: "Fijados", pt: "Fixados" } },
  { file: "app/shared/sidebar/pickerData.ts", key: "Archived\u0004chat", count: 1, words: { en: "Archived", es: "Archivado", pt: "Arquivado" } },
  { file: "app/shared/ui/AccountMenu.tsx", key: "Dark\u0004theme", count: 1, words: { en: "Dark", es: "Oscuro", pt: "Escuro" } },
  { file: "app/shared/ui/AccountMenu.tsx", key: "Light\u0004theme", count: 1, words: { en: "Light", es: "Claro", pt: "Claro" } },
  { file: "app/shared/ui/McpServerPicker.tsx", key: "Connected\u0004server", count: 1, words: { en: "Connected", es: "Conectado", pt: "Conectado" } },
  { file: "app/shared/ui/ModelPicker.tsx", key: "recommended\u0004model", count: 1, words: { en: "recommended", es: "recomendado", pt: "recomendado" } },
  { file: "app/shared/ui/PalettePicker.tsx", key: "Custom\u0004palette", count: 1, words: { en: "Custom", es: "Personalizada", pt: "Personalizada" } },
  { file: "app/shared/ui/PromptLibrary.tsx", key: "Private\u0004prompt", count: 1, words: { en: "Private", es: "Privada", pt: "Privada" } },
  { file: "app/shared/ui/StatusChip.tsx", key: "active\u0004patrol", count: 1, words: { en: "active", es: "activa", pt: "ativa" } },
  { file: "app/shared/ui/StatusChip.tsx", key: "blocked\u0004task", count: 1, words: { en: "blocked", es: "bloqueada", pt: "bloqueada" } },
  { file: "app/shared/ui/StatusChip.tsx", key: "cancelled\u0004patrol", count: 1, words: { en: "cancelled", es: "cancelada", pt: "cancelada" } },
  { file: "app/shared/ui/StatusChip.tsx", key: "cancelled\u0004task", count: 1, words: { en: "cancelled", es: "cancelada", pt: "cancelada" } },
  { file: "app/shared/ui/StatusChip.tsx", key: "completed\u0004patrol", count: 1, words: { en: "completed", es: "completada", pt: "concluída" } },
  { file: "app/shared/ui/StatusChip.tsx", key: "dead_lettered\u0004task", count: 1, words: { en: "dead_lettered", es: "apartada por fallos repetidos", pt: "suspensa por falhas repetidas" } },
  { file: "app/shared/ui/StatusChip.tsx", key: "failed\u0004run", count: 1, words: { en: "failed", es: "fallida", pt: "com falha" } },
  { file: "app/shared/ui/StatusChip.tsx", key: "leased\u0004run", count: 1, words: { en: "leased", es: "reservada", pt: "reservada" } },
  { file: "app/shared/ui/StatusChip.tsx", key: "leased\u0004task", count: 1, words: { en: "leased", es: "reservada", pt: "reservada" } },
  { file: "app/shared/ui/StatusChip.tsx", key: "scheduled\u0004task", count: 1, words: { en: "scheduled", es: "programada", pt: "agendada" } },
  { file: "app/shared/ui/StatusChip.tsx", key: "stopped\u0004run", count: 1, words: { en: "stopped", es: "detenida", pt: "parada" } },
  { file: "app/shared/ui/StatusChip.tsx", key: "succeeded\u0004run", count: 1, words: { en: "succeeded", es: "completada", pt: "concluída" } },
];
const SRC = join(import.meta.dirname ?? __dirname, "../../..");

describe("each place that shows a word about a thing names the thing", () => {
  it.each(SITES)("$file shows $key", ({ file, key, count, words }) => {
    const written = `("${key.replace("\u0004", "\\u0004")}")`;
    const source = readFileSync(join(SRC, file), "utf8");
    expect(source.split(written).length - 1).toBe(count);
    for (const lang of LANGUAGES) expect(translate(lang, key)).toBe(words[lang]);
  });

  it("writes a team learning's retired mark in Portuguese as a memory's", () => {
    expect(translate("pt", " · retired\u0004learning")).toBe(" · retirada");
    expect(translate("es", " · retired\u0004learning")).toBe(" · retirado");
    expect(translate("en", " · retired\u0004learning")).toBe(" · retired");
  });
});
