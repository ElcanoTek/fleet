import { readFileSync } from "node:fs";
import { join } from "node:path";
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import type { AdminPatrol } from "@/app/settings/admin/chats/api";
import type { Task } from "@/app/shared/lib/orchestratorApi";
import { translate, type Language } from ".";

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
type Words = Record<Language, string>;

async function inLanguage(lang: Language) {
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
  ["unknown", { en: "unknown", es: "desconocida", pt: "desconhecida" }],
  ["pending", { en: "pending", es: "pendiente", pt: "pendente" }],
];
const RUN_STATES: [string, Words][] = [
  ["leased", { en: "leased", es: "reservada", pt: "reservada" }],
  ["succeeded", { en: "succeeded", es: "completada", pt: "concluída" }],
  ["failed", { en: "failed", es: "fallida", pt: "falhou" }],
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
  });

  it("names a list of chats, and the sidebar's list of pinned items, in the plural", async () => {
    const { scopes, sidebar } = await inLanguage(lang);
    const shared: Words = { en: "Shared", es: "Compartidos", pt: "Partilhados" };
    expect(scopes.CHAT_SCOPES.find((s) => s.value === "shared")?.label).toBe(shared[lang]);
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

  it("badges a memory as a memory's state (Settings → Memories)", async () => {
    await inLanguage(lang);
    const memories = [
      { id: "m1", content: "Deal names may contain typos.", source: "proposed", pinned: true, created_at: 1700000000, updated_at: 1700000000 },
      { id: "m2", content: "Old rule.", source: "manual", pinned: false, retired_at: 1700000500, created_at: 1700000000, updated_at: 1700000000 },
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
    const [row] = await screen.findAllByTestId("settings-memory-row");
    expect(within(row).getByText(pinned[lang])).toBeTruthy();
    expect(within(row).getByTitle(pinned[lang])).toBeTruthy();
    expect(within(row).getByText(proposed[lang])).toBeTruthy();
    fireEvent.click(screen.getByText(translate(lang, "Retired ({0})", [1])));
    const [retiredRow] = await screen.findAllByTestId("settings-memory-row");
    expect(within(retiredRow).getByText(retired[lang])).toBeTruthy();
  });
});

// Every place that shows such a word, with the noun it names and its words
// in each language. A place that loses its noun (or never had one) fails
// here as well as in the source check.
const SITES: { file: string; key: string; count: number; words: Words }[] = [
  { file: "app/settings/admin/doctor/page.tsx", key: "ok\u0004check", count: 1, words: { en: "ok", es: "correcta", pt: "correta" } },
  { file: "app/settings/admin/doctor/page.tsx", key: "skipped\u0004check", count: 1, words: { en: "skipped", es: "omitida", pt: "ignorada" } },
  { file: "app/lib/i18n/ownedLabels.ts", key: "ok\u0004budget", count: 1, words: { en: "ok", es: "correcto", pt: "correto" } },
  { file: "app/orchestrator/LogTimeline.tsx", key: "ok\u0004step", count: 1, words: { en: "ok", es: "correcto", pt: "correto" } },
  { file: "app/chat/ui/ChatChips.tsx", key: "stopped\u0004turn", count: 2, words: { en: "stopped", es: "detenido", pt: "parado" } },
  { file: "app/chat/ui/ProjectHome.tsx", key: "unknown\u0004author", count: 1, words: { en: "unknown", es: "desconocido", pt: "desconhecido" } },
  { file: "app/chat/ui/ProjectHome.tsx", key: "Pinned\u0004learning", count: 2, words: { en: "Pinned", es: "Fijado", pt: "Fixada" } },
  { file: "app/chat/ui/MemoryManagerDialog.tsx", key: "Pinned\u0004memories", count: 1, words: { en: "Pinned", es: "Fijados", pt: "Fixadas" } },
  { file: "app/chat/ui/MemoryManagerDialog.tsx", key: "Active\u0004memories", count: 1, words: { en: "Active", es: "Activos", pt: "Ativas" } },
  { file: "app/chat/ui/MemoryManagerDialog.tsx", key: "Retired\u0004memories", count: 1, words: { en: "Retired", es: "Retirados", pt: "Retiradas" } },
  { file: "app/chat/ui/MemoryManagerDialog.tsx", key: "Pinned\u0004memory", count: 1, words: { en: "Pinned", es: "Fijado", pt: "Fixada" } },
  { file: "app/chat/ui/MemoryManagerDialog.tsx", key: "Proposed\u0004memory", count: 1, words: { en: "Proposed", es: "Propuesto", pt: "Proposta" } },
  { file: "app/settings/memories/page.tsx", key: "Pinned\u0004memory", count: 2, words: { en: "Pinned", es: "Fijado", pt: "Fixada" } },
  { file: "app/settings/memories/page.tsx", key: "Retired\u0004memory", count: 1, words: { en: "Retired", es: "Retirado", pt: "Retirada" } },
  { file: "app/settings/memories/page.tsx", key: "Proposed\u0004memory", count: 1, words: { en: "Proposed", es: "Propuesto", pt: "Proposta" } },
  { file: "app/chat/ui/ConversationSidebar.tsx", key: "Pinned\u0004items", count: 2, words: { en: "Pinned", es: "Fijados", pt: "Fixados" } },
  { file: "app/shared/sidebar/SidebarEditor.tsx", key: "Pinned\u0004items", count: 1, words: { en: "Pinned", es: "Fijados", pt: "Fixados" } },
  { file: "app/shared/sidebar/layout.ts", key: "Pinned\u0004items", count: 1, words: { en: "Pinned", es: "Fijados", pt: "Fixados" } },
  { file: "app/chat/ui/ConversationSidebar.tsx", key: "Archived\u0004conversations", count: 2, words: { en: "Archived", es: "Archivadas", pt: "Arquivadas" } },
  { file: "app/settings/admin/chats/page.tsx", key: "Archived\u0004chats", count: 1, words: { en: "Archived", es: "Archivados", pt: "Arquivados" } },
  { file: "app/chat/ui/ConversationSidebar.tsx", key: "Archived\u0004chat", count: 1, words: { en: "Archived", es: "Archivado", pt: "Arquivado" } },
  { file: "app/shared/sidebar/pickerData.ts", key: "Archived\u0004chat", count: 1, words: { en: "Archived", es: "Archivado", pt: "Arquivado" } },
  { file: "app/shared/sidebar/SidebarEditor.tsx", key: "Archived\u0004chat", count: 1, words: { en: "Archived", es: "Archivado", pt: "Arquivado" } },
  { file: "app/shared/sidebar/SidebarEditor.tsx", key: "Hidden\u0004item", count: 1, words: { en: "Hidden", es: "Oculto", pt: "Oculto" } },
  { file: "app/shared/sidebar/SidebarEditor.tsx", key: "Hidden\u0004chats", count: 1, words: { en: "Hidden", es: "Ocultos", pt: "Ocultos" } },
  { file: "app/shared/sidebar/SidebarEditor.tsx", key: "Default\u0004icon", count: 1, words: { en: "Default", es: "Predeterminado", pt: "Predefinido" } },
  { file: "app/chat/ui/conversationOrganization.ts", key: "Shared\u0004chats", count: 1, words: { en: "Shared", es: "Compartidos", pt: "Partilhados" } },
  { file: "app/chat/ui/Composer.tsx", key: "Shared\u0004chat", count: 1, words: { en: "Shared", es: "Compartido", pt: "Partilhado" } },
  { file: "app/chat/ui/OutputShareMarkers.tsx", key: "Shared\u0004file", count: 1, words: { en: "Shared", es: "Compartido", pt: "Partilhado" } },
  { file: "app/chat/ui/ShareDialog.tsx", key: "Active\u0004multiplayer", count: 1, words: { en: "Active", es: "Activo", pt: "Ativo" } },
  { file: "app/settings/skills/page.tsx", key: "Active\u0004skill", count: 1, words: { en: "Active", es: "Activa", pt: "Ativa" } },
  { file: "app/settings/skills/page.tsx", key: "Disabled\u0004skill", count: 1, words: { en: "Disabled", es: "Desactivada", pt: "Desativada" } },
  { file: "app/settings/personas/page.tsx", key: "Default\u0004persona", count: 1, words: { en: "Default", es: "Predeterminado", pt: "Predefinido" } },
  { file: "app/chat/ui/ToolsPickerParts.tsx", key: "Default\u0004seat", count: 2, words: { en: "Default", es: "Predeterminada", pt: "Predefinida" } },
  { file: "app/settings/connections/page.tsx", key: "Default\u0004seat", count: 1, words: { en: "Default", es: "Predeterminada", pt: "Predefinida" } },
  { file: "app/settings/connections/page.tsx", key: "Connected\u0004seat", count: 1, words: { en: "Connected", es: "Conectada", pt: "Ligada" } },
  { file: "app/shared/ui/McpServerPicker.tsx", key: "Connected\u0004server", count: 1, words: { en: "Connected", es: "Conectado", pt: "Ligado" } },
];
const SRC = join(import.meta.dirname ?? __dirname, "../../..");

describe("each place that shows a word about a thing names the thing", () => {
  it.each(SITES)("$file shows $key", ({ file, key, count, words }) => {
    const written = `("${key.replace("\u0004", "\\u0004")}")`;
    const source = readFileSync(join(SRC, file), "utf8");
    expect(source.split(written).length - 1).toBe(count);
    for (const lang of LANGUAGES) expect(translate(lang, key)).toBe(words[lang]);
  });

  it("writes a memory's or a team learning's retired mark in Portuguese as a memory's", () => {
    expect(translate("pt", " · retired")).toBe(" · retirada");
    expect(translate("es", " · retired")).toBe(" · retirado");
  });
});
