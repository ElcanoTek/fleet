import { memoryKindLabel } from "@/app/lib/i18n/ownedLabels";
import { t as tr } from "@/app/lib/i18n";
import { useCallback, useEffect, useState } from "react";
import {
  btnClass,
  InlineConfirmButton,
  SETTINGS_INPUT,
  useFocusOnOpen,
} from "../ui/atoms";
import {
  ConnEmpty,
  ConnField,
  ConnPanel,
  ConnPanelHead,
  ConnPanelSub,
  SetSection,
} from "../ui/panels";
import {
  deleteMemory,
  listMemories,
  MEMORY_KINDS,
  MemoriesApiError,
  patchMemory,
  promoteMemory,
  saveMemory,
  type MemoryPatch,
  type UserMemory,
} from "@/app/shared/lib/memoriesApi";
import { MemoryCleanup } from "@/app/shared/memories/MemoryCleanup";
import { MemoryOverview } from "@/app/shared/memories/MemoryOverview";
import { MemoryPrefsStrip } from "@/app/shared/memories/MemoryPrefsStrip";
import { MemoryRow } from "@/app/shared/memories/MemoryRow";
import { useClientConfig } from "@/app/lib/useClientConfig";
import { MemoryTeamChatsBox } from "@/app/shared/memories/MemoryTeamChatsBox";
import { MemoryTeamChatsBar } from "@/app/shared/memories/MemoryTeamChatsBar";
import { MemorySuggestions } from "@/app/shared/memories/MemorySuggestions";
import { filterMemories, isSuggestion, type MemoryFilter } from "@/app/shared/memories/memoryStatus";
import { errorMessage } from "@/app/shared/lib/errorMessage";
import { fetchMe } from "@/app/shared/lib/account";
import { redirectToLogin } from "@/app/settings/lib/getGated";
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select";

type ProjectSummary = {
  id: string;
  name: string;
  team_id?: string;
};

const LOADING =
  "m-0 py-3 text-center text-[0.79rem] text-[var(--color-text-muted)]";

export default function MemoriesPage() {
  const [memories, setMemories] = useState<UserMemory[] | null>(null);
  const [injectionCap, setInjectionCap] = useState<number | null>(null);
  const [inTeam, setInTeam] = useState(false);
  const [teamProjects, setTeamProjects] = useState<ProjectSummary[]>([]);
  const [readOnlyViewer, setReadOnlyViewer] = useState(false);
  const [filter, setFilter] = useState<MemoryFilter>("active");
  const [kindFilter, setKindFilter] = useState("");
  const [search, setSearch] = useState("");
  const [draft, setDraft] = useState("");
  const [kindDraft, setKindDraft] = useState<string>("fact");
  // "Use in team chats" for the new memory, once the user has changed it.
  const { teamChatsSharedByDefault = false } = useClientConfig();
  const [teamChatsDraft, setTeamChatsDraft] = useState<boolean | null>(null);
  const newInTeamChats = teamChatsDraft ?? teamChatsSharedByDefault;
  const [editingId, setEditingId] = useState<string | null>(null);
  // Edit loads a memory into the form at the top of the page. Putting the
  // cursor in it is what shows that something happened: on a long list the
  // form is off screen and the press otherwise changed nothing visible.
  const editFieldRef = useFocusOnOpen<HTMLTextAreaElement>(editingId !== null, editingId);
  const [promoteId, setPromoteId] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);

  const loadMemories = useCallback(async () => {
    try {
      const list = await listMemories(tr("Unable to load memories"));
      setMemories(list.memories);
      setInjectionCap(list.injectionCap);
      setInTeam(list.team !== "");
    } catch (err) {
      if (err instanceof MemoriesApiError && err.status === 401) {
        redirectToLogin();
        return;
      }
      setError(errorMessage(err, tr("Unable to load memories.")));
      setMemories((cur) => cur ?? []);
    }
  }, []);

  useEffect(() => {
    let cancelled = false;
    queueMicrotask(() => {
      if (!cancelled) void loadMemories();
    });
    // Optional viewer-role check (shared/lib/account).
    void fetchMe().then((me) => {
      if (!cancelled && me?.role === "viewer") setReadOnlyViewer(true);
    });
    void (async () => {
      try {
        const res = await fetch("/api/projects", { cache: "no-store" });
        if (!res.ok || cancelled) return;
        const data = (await res.json()) as { projects?: ProjectSummary[] };
        if (!cancelled) {
          setTeamProjects((data.projects ?? []).filter((p) => Boolean(p.team_id)));
        }
      } catch {
        // Optional team project list for promoting memories.
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [loadMemories]);

  const handleSave = async () => {
    const content = draft.trim();
    if (!content || busy) return;
    setBusy(true);
    setError(null);
    setNotice(null);
    try {
      await saveMemory(
        { id: editingId, content, kind: kindDraft, teamChats: inTeam ? newInTeamChats : undefined },
        tr("Unable to save memory"),
      );
      const wasEditing = editingId !== null;
      setDraft("");
      setKindDraft("fact");
      setTeamChatsDraft(null);
      setEditingId(null);
      setNotice(wasEditing ? tr("Memory updated.") : tr("Memory added."));
      await loadMemories();
    } catch (err) {
      setError(errorMessage(err, tr("Unable to save memory.")));
    } finally {
      setBusy(false);
    }
  };

  const handlePatch = async (id: string, patch: MemoryPatch) => {
    setError(null);
    setNotice(null);
    try {
      await patchMemory(id, patch, tr("Unable to update memory"));
      await loadMemories();
    } catch (err) {
      setError(errorMessage(err, tr("Unable to update memory.")));
    }
  };

  const handleDelete = async (id: string) => {
    setError(null);
    setNotice(null);
    try {
      await deleteMemory(id, tr("Unable to delete memory"));
      setMemories((cur) => (cur ? cur.filter((m) => m.id !== id) : cur));
      if (editingId === id) {
        setEditingId(null);
        setDraft("");
      }
      setNotice(tr("Memory deleted."));
    } catch (err) {
      setError(errorMessage(err, tr("Unable to delete memory.")));
    }
  };

  const handlePromote = async (id: string, projectId: string) => {
    setError(null);
    setNotice(null);
    try {
      await promoteMemory(id, projectId, tr("Unable to move memory to team learnings"));
      setPromoteId(null);
      setNotice(tr("Moved to project team learnings."));
      await loadMemories();
    } catch (err) {
      setError(
        errorMessage(err, tr("Unable to move memory to team learnings.")),
      );
    }
  };

  const allMemories = memories ?? [];
  const saved = allMemories.filter((m) => !isSuggestion(m));
  const listed = filterMemories(allMemories, { filter, kind: kindFilter, query: search });
  const reload = () => void loadMemories();

  return (
    <SetSection
      title={tr("Memories")}
      intro={tr("Facts and preferences the assistant remembers in every chat you start.")}
    >
      {error ? (
        <p
          role="alert"
          className="mb-3 rounded-[var(--radius-md)] border border-[color-mix(in_srgb,var(--color-danger)_45%,transparent)] bg-[color-mix(in_srgb,var(--color-danger)_10%,transparent)] px-3 py-2 text-[0.78rem] text-[var(--color-danger)]"
        >
          {error}
        </p>
      ) : null}
      {notice ? (
        <p
          role="status"
          className="mb-3 rounded-[var(--radius-md)] border border-[color-mix(in_srgb,var(--color-accent)_40%,transparent)] bg-[color-mix(in_srgb,var(--color-accent)_10%,transparent)] px-3 py-2 text-[0.78rem] text-[var(--color-text-primary)]"
        >
          {notice}
        </p>
      ) : null}

      {!readOnlyViewer ? (
        <>
          <MemorySuggestions memories={allMemories} inTeam={inTeam} teamChatsByDefault={teamChatsSharedByDefault} onChanged={reload} />
          <MemoryPrefsStrip />
        </>
      ) : null}

      {!readOnlyViewer ? (
        <ConnPanel>
          <ConnPanelHead
            title={editingId ? tr("Edit memory") : tr("Add a memory")}
          />
              <ConnPanelSub>
                {tr("Good memories are standing rules and preferences (for example, “Deal names may contain intentional typos; never correct them”), not temporary numbers.")}
              </ConnPanelSub>
              <div className="grid gap-3">
                <ConnField label={tr("Memory")}>
                  <textarea
                    ref={editFieldRef}
                    aria-label={tr("Memory text")}
                    rows={3}
                    placeholder={tr("Remember that deal names may contain intentional typos; never correct them.")}
                    value={draft}
                    onChange={(e) => setDraft(e.target.value)}
                    className={SETTINGS_INPUT}
                  />
                </ConnField>
                {inTeam && !editingId ? (
                  <MemoryTeamChatsBox checked={newInTeamChats} onChange={setTeamChatsDraft} />
                ) : null}
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex items-center gap-2">
                    <label
                      htmlFor="settings-memory-kind"
                      className="text-[0.75rem] font-medium text-[var(--color-text-secondary)]"
                    >
                      {tr("Kind")}
                    </label>
                    <NativeSelect
                      id="settings-memory-kind"
                      size="sm"
                      className="w-auto"
                      value={kindDraft}
                      onChange={(e) => setKindDraft(e.target.value)}
                    >
                      {MEMORY_KINDS.map((k) => (
                        <NativeSelectOption key={k} value={k}>
                          {memoryKindLabel(k)}
                        </NativeSelectOption>
                      ))}
                    </NativeSelect>
                  </div>
                  <div className="flex items-center gap-2">
                    {editingId ? (
                      <button
                        type="button"
                        className={btnClass({ sm: true, reveal: true })}
                        onClick={() => {
                          setEditingId(null);
                          setDraft("");
                          setKindDraft("fact");
                        }}
                      >
                        {tr("Cancel edit")}
                      </button>
                    ) : null}
                    <button
                      type="button"
                      disabled={!draft.trim() || busy}
                      onClick={() => void handleSave()}
                      className={btnClass({ variant: "primary", sm: true })}
                    >
                      {busy
                        ? tr("Saving…")
                        : editingId
                          ? tr("Save changes")
                          : tr("Add memory")}
                    </button>
                  </div>
                </div>
              </div>
            </ConnPanel>
          ) : null}

          <ConnPanel>
            <ConnPanelHead title={tr("Saved memories")}>
              {saved.length > 0 ? (
                <input
                  type="search"
                  aria-label={tr("Search memories")}
                  placeholder={tr("Filter memories…")}
                  value={search}
                  onChange={(e) => setSearch(e.target.value)}
                  className="w-48 rounded-[var(--radius-md)] border border-[var(--color-border)] bg-[var(--color-overlay-soft)] px-2.5 py-1 text-[0.78rem] text-[var(--color-text-primary)] outline-none placeholder:text-[var(--color-text-muted)] focus-visible:border-[var(--color-border-strong)] focus-visible:shadow-[var(--focus-ring)]"
                />
              ) : null}
            </ConnPanelHead>
            <ConnPanelSub>
              {tr("Pinned memories come first. Retire a memory to stop using it in new chats while keeping a record of it.")}
            </ConnPanelSub>

            {!readOnlyViewer && saved.length > 1 ? <MemoryCleanup onChanged={reload} /> : null}
            {memories !== null ? (
              <div className="mb-3">
                <MemoryOverview
                  memories={memories}
                  injectionCap={injectionCap}
                  filter={filter}
                  onFilter={setFilter}
                  kind={kindFilter}
                  onKind={setKindFilter}
                  inTeam={inTeam}
                />
              </div>
            ) : null}

            {memories === null ? (
              <p className={LOADING}>{tr("Loading memories…")}</p>
            ) : listed.length === 0 ? (
              <ConnEmpty>
                {saved.length === 0
                  ? tr("No memories saved yet. Add one above or tell the assistant in chat “remember this: …”.")
                  : tr("No memories match this filter.")}
              </ConnEmpty>
            ) : (
              <div className="grid gap-2">
                {inTeam && !readOnlyViewer ? (
                  <MemoryTeamChatsBar listed={listed} removing={filter === "team"} onChanged={reload} />
                ) : null}
                {listed.map((memory) => (
                  <MemoryRow
                    key={memory.id}
                    memory={memory}
                    inTeam={inTeam}
                    readOnly={readOnlyViewer}
                    onPatch={(patch) => void handlePatch(memory.id, patch)}
                    onEdit={() => {
                      setEditingId(memory.id);
                      setDraft(memory.content);
                      setKindDraft(memory.kind ?? "fact");
                    }}
                    onMove={
                      teamProjects.length === 0
                        ? undefined
                        : () => {
                            if (teamProjects.length === 1) void handlePromote(memory.id, teamProjects[0].id);
                            else setPromoteId(promoteId === memory.id ? null : memory.id);
                          }
                    }
                    deleteButton={
                      <InlineConfirmButton label={tr("Delete")} onConfirm={() => void handleDelete(memory.id)} />
                    }
                  >
                      {promoteId === memory.id && teamProjects.length > 1 ? (
                        <div className="mt-1 flex flex-wrap items-center gap-2 rounded-[var(--radius-md)] border border-[var(--color-border)] bg-[var(--color-overlay-soft)] px-3 py-2 text-[0.75rem]">
                          <span className="text-[var(--color-text-secondary)]">
                            {tr("Move into project:")}
                          </span>
                          {teamProjects.map((p) => (
                            <button
                              key={p.id}
                              type="button"
                              className={btnClass({ sm: true, reveal: true })}
                              onClick={() => void handlePromote(memory.id, p.id)}
                            >
                              {p.name}
                            </button>
                          ))}
                          <button
                            type="button"
                            className={btnClass({ sm: true })}
                            onClick={() => setPromoteId(null)}
                          >
                            {tr("Cancel")}</button>
                        </div>
                      ) : null}
                  </MemoryRow>
                ))}
              </div>
            )}
          </ConnPanel>
    </SetSection>
  );
}
