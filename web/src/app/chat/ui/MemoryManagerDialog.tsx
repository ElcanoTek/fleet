import { memoryKindLabel } from "@/app/lib/i18n/ownedLabels";
import { tCount } from "@/app/lib/i18n";
import { t as tr } from "@/app/lib/i18n";
// MemoryManagerDialog — chat's "Memories" modal (personal list and
// the open project's team learnings) and the project picker for "Move to
// team learnings", built on the standard .picker-modal sheet/dialog shell.

import { useId, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { CloseButton } from "@/app/shared/ui/CloseButton";
import { Icon } from "@/app/shared/ui/Icon";
import { Segmented } from "@/app/shared/ui/Segmented";
import { useDialogA11y } from "@/app/shared/ui/useDialogA11y";
import { PageMemoryProvider } from "@/app/shared/hooks/usePageMemory";
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select";
import { MEMORY_KINDS } from "@/app/shared/lib/memoriesApi";
import { MemoryCleanup } from "@/app/shared/memories/MemoryCleanup";
import { MemoryOverview } from "@/app/shared/memories/MemoryOverview";
import { MemoryPrefsStrip } from "@/app/shared/memories/MemoryPrefsStrip";
import { MemoryRow } from "@/app/shared/memories/MemoryRow";
import { MemoryTeamChatsBox } from "@/app/shared/memories/MemoryTeamChatsBox";
import { MemoryTeamChatsBar } from "@/app/shared/memories/MemoryTeamChatsBar";
import { MemorySuggestions } from "@/app/shared/memories/MemorySuggestions";
import { filterMemories, isSuggestion, type MemoryFilter } from "@/app/shared/memories/memoryStatus";
import type { ProposalOutcome } from "@/app/shared/memories/useMemoryProposalActions";
import { memoryModalSubtitle } from "./memoryModalCopy";
import { TeamLearningsPanel } from "./ProjectHome";
import { openedByTouch } from "./toolsPicker";
import type { ChatMemories, MemoryView } from "./useChatMemories";

/** A team-shared project a personal memory can move into. */
export type PromoteTarget = { id: string; name: string; team_id?: string };

/** The open chat's project, in the shape the memory views need (Item D1). */
export type MemoryProject = { id: string; name: string; teamShared: boolean };

export function MemoryManagerDialog({
  mem,
  activeMemoryView,
  activeProjectForMemory,
  activeProjectOwner,
  teamSharedProjects,
  userEmail,
  onSuggestionsResolved,
  onMemoryEdited,
  onMemoryDeleted,
}: {
  mem: ChatMemories;
  /** memoryView, falling back to "list" outside a project (see chat-experience). */
  activeMemoryView: MemoryView;
  activeProjectForMemory: MemoryProject | null;
  /** The open project's owner, for the team learnings panel. */
  activeProjectOwner: string;
  teamSharedProjects: PromoteTarget[];
  userEmail: string;
  /** A suggestion answered here: the open chat may show it as well. */
  onSuggestionsResolved?: (ids: string[], outcome: ProposalOutcome) => void;
  /** A saved memory changed here: the open chat may note it as saved. */
  onMemoryEdited?: (id: string, content: string) => void;
  onMemoryDeleted?: (id: string) => void;
}) {
  const {
    memories,
    injectionCap,
    team,
    chatUse,
    memoryView,
    setMemoryView,
    setMemoryManagerOpen,
    setPromoteMemoryId,
    memoryDraft,
    setMemoryDraft,
    memoryKindDraft,
    setMemoryKindDraft,
    teamChatsByDefault,
    newInTeamChats,
    setNewInTeamChats,
    editingMemoryId,
    memoryError,
    isLoadingMemories,
    isSavingMemory,
    loadMemories,
    saveMemory,
    promoteMemoryToProject,
    deleteMemory,
    patchMemory,
    editMemory,
    cancelEdit,
  } = mem;

  const [searchQuery, setSearchQuery] = useState("");
  const [statusFilter, setStatusFilter] = useState<MemoryFilter>("active");
  const [kindFilter, setKindFilter] = useState("");
  const panelRef = useRef<HTMLDivElement | null>(null);
  const textareaRef = useRef<HTMLTextAreaElement | null>(null);

  useDialogA11y(true, panelRef, () => setMemoryManagerOpen(false), {
    initialFocusRef: openedByTouch() ? panelRef : textareaRef,
  });

  const saved = memories.filter((m) => !isSuggestion(m));
  const listed = filterMemories(memories, { filter: statusFilter, kind: kindFilter, query: searchQuery });

  const isTeamView = memoryView === "team" && Boolean(activeProjectForMemory);

  // My memory and Team learnings take turns in the body, so what is typed
  // under Team learnings (a new learning, an edit) lives in the dialog's
  // memory (usePageMemory): it is still there after a look at My memory, and
  // closing the dialog starts it empty again.
  const modalContent = (
    <PageMemoryProvider>
    <div className="scrim fixed inset-0 z-[1200] flex items-stretch justify-center p-0 sm:items-center sm:p-4">
      <button
        type="button"
        tabIndex={-1}
        aria-hidden="true"
        onClick={() => setMemoryManagerOpen(false)}
        className="absolute inset-0 cursor-default"
      />
      <div
        ref={panelRef}
        tabIndex={-1}
        role="dialog"
        aria-modal="true"
        aria-label={tr("Memories")}
        data-testid="memory-manager-dialog"
        className="picker-modal relative z-10 outline-none sm:max-w-[40rem]"
      >
        <div className="picker-modal__head">
          <span aria-hidden="true" className="picker-icon-tile shrink-0">
            <Icon name="brain" className="size-4" />
          </span>
          <div className="min-w-0 flex-1">
            <h2 className="picker-modal__title">{tr("Memories")}</h2>
            <p className="m-0 text-[0.75rem] leading-[1.35] text-[var(--color-text-subtle)]">
              {memoryModalSubtitle(activeMemoryView, {
                userEmail,
                projectName: activeProjectForMemory?.name,
              })}
            </p>
          </div>
          <CloseButton
            label={tr("Close memories")}
            onClick={() => setMemoryManagerOpen(false)}
            className="any-pointer-coarse:size-11"
          />
        </div>

        <div className="picker-modal__rail">
          {activeProjectForMemory ? (
            <div className="flex items-center">
              <Segmented
                label={tr("Memory view")}
                value={activeMemoryView}
                options={[
                  { value: "list", label: tr("My memory") },
                  { value: "team" as const, label: tr("Team learnings") },
                ]}
                onChange={setMemoryView}
              />
            </div>
          ) : null}
          {!isTeamView ? (
            <>
              <div className="relative">
                <Icon
                  name="search"
                  className="pointer-events-none absolute left-2.5 top-1/2 size-3.5 -translate-y-1/2 text-[var(--color-text-subtle)]"
                />
                <input
                  type="search"
                  aria-label={tr("Search memories")}
                  placeholder={tr("Search memories…")}
                  value={searchQuery}
                  onChange={(e) => setSearchQuery(e.target.value)}
                  className="h-8 w-full rounded-[var(--radius-md)] border border-[var(--color-border)] bg-[var(--color-surface-1)] pl-8 pr-2.5 text-[0.78rem] text-[var(--color-text-primary)] outline-none placeholder:text-[var(--color-text-muted)] focus:border-[var(--color-accent)]"
                />
              </div>
              <MemoryOverview
                memories={memories}
                injectionCap={injectionCap}
                filter={statusFilter}
                onFilter={setStatusFilter}
                kind={kindFilter}
                onKind={setKindFilter}
                inTeam={team !== ""}
                chat={chatUse}
              />
            </>
          ) : null}
        </div>

        {isTeamView && activeProjectForMemory ? (
          <div className="picker-modal__body">
            <TeamLearningsPanel
              projectId={activeProjectForMemory.id}
              projectOwner={activeProjectOwner}
              userEmail={userEmail}
              teamShared={activeProjectForMemory.teamShared}
            />
          </div>
        ) : (
          <div className="picker-modal__body grid content-start gap-3 [&>section]:mb-0">
            <MemorySuggestions
              memories={memories}
              inTeam={team !== ""}
              teamChatsByDefault={teamChatsByDefault}
              onChanged={() => void loadMemories()}
              onResolved={onSuggestionsResolved}
            />
            <div className="grid gap-2.5 rounded-[var(--radius-md)] border border-[var(--color-border)] bg-[var(--color-surface-2)] p-3">
              <textarea
                ref={textareaRef}
                rows={3}
                aria-label={tr("Memory text")}
                className="min-h-[4.5rem] w-full resize-y rounded-[var(--radius-md)] border border-[var(--color-border-strong)] bg-[var(--color-surface-1)] px-3 py-2 text-[0.84rem] leading-[1.5] text-[var(--color-text-primary)] outline-none placeholder:text-[var(--color-text-muted)] focus:border-[var(--color-accent)]"
                placeholder={tr("Remember that deal names may contain intentional typos.")}
                value={memoryDraft}
                onChange={(event) => setMemoryDraft(event.target.value)}
              />
              {team && !editingMemoryId ? (
                <MemoryTeamChatsBox checked={newInTeamChats} onChange={setNewInTeamChats} />
              ) : null}
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex items-center gap-2">
                  <label
                    className="font-[family-name:var(--font-code)] text-[0.6875rem] uppercase tracking-[0.08em] text-[var(--color-text-subtle)]"
                    htmlFor="memory-kind"
                  >
                    {tr("Kind")}
                  </label>
                  <NativeSelect
                    id="memory-kind"
                    size="sm"
                    className="w-auto"
                    value={memoryKindDraft}
                    onChange={(event) =>
                      setMemoryKindDraft(event.target.value)
                    }
                  >
                    {MEMORY_KINDS.map((k) => (
                      <NativeSelectOption key={k} value={k}>
                        {memoryKindLabel(k)}
                      </NativeSelectOption>
                    ))}
                  </NativeSelect>
                </div>
                <div className="flex items-center gap-2">
                  {editingMemoryId ? (
                    <button
                      type="button"
                      className="btn btn-ghost btn-sm"
                      onClick={cancelEdit}
                    >
                      {tr("Cancel edit")}
                    </button>
                  ) : null}
                  <button
                    type="button"
                    className="btn btn-primary btn-sm"
                    disabled={!memoryDraft.trim() || isSavingMemory}
                    onClick={() =>
                      void saveMemory().then((edited) => {
                        if (edited) onMemoryEdited?.(edited.id, edited.content);
                      })
                    }
                  >
                    {isSavingMemory
                      ? tr("Saving...")
                      : editingMemoryId
                        ? tr("Save changes")
                        : tr("Add memory")}
                  </button>
                </div>
              </div>
            </div>

            {memoryError ? (
              <div
                role="alert"
                className="rounded-[var(--radius-md)] border border-[var(--color-danger,#dc2626)] bg-[color-mix(in_srgb,var(--color-danger,#dc2626)_10%,transparent)] px-3 py-2 text-[0.75rem] text-[var(--color-danger,#dc2626)]"
              >
                {memoryError}
              </div>
            ) : null}

            {isLoadingMemories && memories.length === 0 ? (
              <p className="py-4 text-center text-[0.8125rem] text-[var(--color-text-muted)]">
                {tr("Loading memories...")}
              </p>
            ) : saved.length === 0 ? (
              <p className="rounded-[var(--radius-md)] border border-dashed border-[var(--color-border)] px-3.5 py-5 text-center text-[0.8125rem] leading-[1.5] text-[var(--color-text-muted)]">
                {tr("No memories yet. Add one manually or tell chat “remember this: ...”.")}
              </p>
            ) : listed.length === 0 ? (
              <p className="rounded-[var(--radius-md)] border border-dashed border-[var(--color-border)] px-3.5 py-5 text-center text-[0.8125rem] leading-[1.5] text-[var(--color-text-muted)]">
                {tr("No memories match your filter.")}
              </p>
            ) : (
              <div className="grid gap-2">
                {team ? (
                  <MemoryTeamChatsBar
                    listed={listed}
                    removing={statusFilter === "team"}
                    onChanged={() => void loadMemories()}
                  />
                ) : null}
                {listed.map((memory) => (
                  <MemoryRow
                    key={memory.id}
                    memory={memory}
                    inTeam={team !== ""}
                    onPatch={(patch) => void patchMemory(memory.id, patch)}
                    onEdit={() => {
                      editMemory(memory);
                      // The field is at the top, out of sight on a long list.
                      textareaRef.current?.focus();
                    }}
                    onMove={
                      teamSharedProjects.length === 0
                        ? undefined
                        : () => {
                            if (teamSharedProjects.length === 1)
                              void promoteMemoryToProject(memory.id, teamSharedProjects[0].id);
                            else setPromoteMemoryId(memory.id);
                          }
                    }
                    onDelete={() =>
                      void deleteMemory(memory.id).then((gone) => {
                        if (gone) onMemoryDeleted?.(memory.id);
                      })
                    }
                  />
                ))}
              </div>
            )}

            {saved.length > 1 ? <MemoryCleanup onChanged={() => void loadMemories()} /> : null}
            <MemoryPrefsStrip />
          </div>
        )}

        <div className="picker-modal__foot">
          <span className="min-w-0 truncate text-[0.75rem] text-[var(--color-text-subtle)]">
            {tCount(saved.length, "{0} memory saved", "{0} memories saved")}
          </span>
          <a href="/settings/memories">
            {tr("Manage in Settings")}
            <Icon name="external-link" className="size-3" />
          </a>
        </div>
      </div>
    </div>
    </PageMemoryProvider>
  );

  if (typeof document === "undefined") {
    return modalContent;
  }
  return createPortal(modalContent, document.body);
}

export function MemoryPromoteDialog({
  id,
  teamSharedProjects,
  promoteMemoryToProject,
  onCancel,
}: {
  /** The memory being moved. */
  id: string;
  teamSharedProjects: PromoteTarget[];
  promoteMemoryToProject: (id: string, projectID: string) => Promise<void>;
  onCancel: () => void;
}) {
  const panelRef = useRef<HTMLDivElement | null>(null);
  useDialogA11y(true, panelRef, onCancel);
  // What the move does (the memory leaves you, the project's members see
  // it) is read out when the panel opens.
  const descriptionId = useId();

  const modalContent = (
    <div className="scrim fixed inset-0 z-[1210] flex items-stretch justify-center p-0 sm:items-center sm:p-4">
      <button
        type="button"
        tabIndex={-1}
        aria-hidden="true"
        onClick={onCancel}
        className="absolute inset-0 cursor-default"
      />
      <div
        ref={panelRef}
        tabIndex={-1}
        role="dialog"
        aria-modal="true"
        aria-label={tr("Move to team learnings")}
        aria-describedby={descriptionId}
        className="picker-modal relative z-10 outline-none sm:max-w-[26rem]"
      >
        <div className="picker-modal__head">
          <span aria-hidden="true" className="picker-icon-tile shrink-0">
            <Icon name="folder" className="size-4" />
          </span>
          <div className="min-w-0 flex-1">
            <h2 className="picker-modal__title">{tr("Move to team learnings")}</h2>
            <p id={descriptionId} className="m-0 text-[0.75rem] leading-[1.35] text-[var(--color-text-subtle)]">
              {tr("Pick the project this belongs to. It leaves your personal memory and every member of that project sees it.")}
            </p>
          </div>
          <CloseButton
            label={tr("Cancel moving the memory")}
            onClick={onCancel}
            className="any-pointer-coarse:size-11"
          />
        </div>
        <div className="picker-modal__body grid content-start gap-1.5">
          {teamSharedProjects.map((p) => (
            <button
              key={p.id}
              type="button"
              className="flex items-center justify-between gap-2 rounded-[var(--radius-md)] border border-[var(--color-border)] bg-[var(--color-surface-2)] px-3.5 py-2.5 text-left text-[0.85rem] font-medium text-[var(--color-text-primary)] transition hover:border-[var(--color-selected-border)] hover:bg-[var(--color-selected-bg)]"
              onClick={() => void promoteMemoryToProject(id, p.id)}
            >
              <span className="truncate">{p.name}</span>
              {p.team_id ? (
                <span className="shrink-0 font-[family-name:var(--font-code)] text-[0.7rem] text-[var(--color-text-muted)]">
                  {p.team_id}
                </span>
              ) : null}
            </button>
          ))}
        </div>
        <div className="picker-modal__foot justify-end">
          <button
            type="button"
            className="btn btn-ghost btn-sm"
            onClick={onCancel}
          >
            {tr("Cancel")}</button>
        </div>
      </div>
    </div>
  );

  if (typeof document === "undefined") {
    return modalContent;
  }
  return createPortal(modalContent, document.body);
}
