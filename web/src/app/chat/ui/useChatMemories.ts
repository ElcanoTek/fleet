import { t as tr } from "@/app/lib/i18n";
// useChatMemories — chat's memory manager state and actions, moved out of
// chat-experience.tsx unchanged (#2008). The requests live in
// shared/lib/memoriesApi.ts (shared with Settings → Memories); the dialog is
// MemoryManagerDialog.tsx.
//
// loadMemories is also a turn-stream dependency (turnStreamDeps): a turn that
// saved a memory refreshes the list. Every call asks the server, and only the
// latest answer is used: a change made while an older load was on its way, or
// the manager opened on another chat, is never left showing the older answer.

import { useRef, useState } from "react";
import { errorMessage } from "@/app/shared/lib/errorMessage";
import {
  deleteMemory as deleteMemoryRequest,
  listMemories,
  patchMemory as patchMemoryRequest,
  promoteMemory,
  saveMemory as saveMemoryRequest,
  type ChatMemoryUse,
  type MemoryPatch,
  type UserMemory,
} from "@/app/shared/lib/memoriesApi";

export type MemoryView = "list" | "team";

/** conversationId: the open chat, whose use of the memories the list states.
 * teamChatsByDefault: new chats here start shared with the team, so new
 * memories start allowed there. */
export function useChatMemories(conversationId?: string | null, teamChatsByDefault = false) {
  const [memories, setMemories] = useState<UserMemory[]>([]);
  const [injectionCap, setInjectionCap] = useState<number | null>(null);
  const [team, setTeam] = useState("");
  const [chatUse, setChatUse] = useState<ChatMemoryUse | null>(null);
  const [memoryManagerOpen, setMemoryManagerOpen] = useState(false);
  // Memory-manager tab: the flat record list (default) or the project's
  // Team learnings, shown only while the open chat is in a project (Item D4) —
  // members manage them without leaving the chat.
  const [memoryView, setMemoryView] = useState<MemoryView>("list");
  // Promotion of a personal memory into a project's team learnings (Item D5).
  // Non-null = the picker is open for this memory id (only when more than one
  // team-shared project is a candidate; with exactly one we just move it).
  const [promoteMemoryId, setPromoteMemoryId] = useState<string | null>(null);
  const [memoryDraft, setMemoryDraft] = useState("");
  const [memoryKindDraft, setMemoryKindDraft] = useState<string>("fact");
  // "Use in team chats" for the new memory, once the user has changed it.
  const [teamChatsDraft, setTeamChatsDraft] = useState<boolean | null>(null);
  const [editingMemoryId, setEditingMemoryId] = useState<string | null>(null);
  const [memoryError, setMemoryError] = useState<string | null>(null);
  const [isLoadingMemories, setIsLoadingMemories] = useState(false);
  const [isSavingMemory, setIsSavingMemory] = useState(false);

  const newInTeamChats = teamChatsDraft ?? (teamChatsByDefault || chatUse?.team_only === true);

  const latestLoad = useRef(0);
  const loadMemories = async () => {
    const load = ++latestLoad.current;
    setIsLoadingMemories(true);
    setMemoryError(null);
    try {
      const list = await listMemories(tr("Unable to load memories"), conversationId);
      if (load !== latestLoad.current) return;
      setMemories(list.memories);
      setInjectionCap(list.injectionCap);
      setTeam(list.team);
      setChatUse(list.chat);
    } catch (err) {
      if (load === latestLoad.current) setMemoryError(errorMessage(err, tr("Unable to load memories.")));
    } finally {
      if (load === latestLoad.current) setIsLoadingMemories(false);
    }
  };

  const openMemoryManager = () => {
    setMemoryManagerOpen(true);
    // The last answer may be about another chat.
    setChatUse(null);
    setMemoryView("list");
    setMemoryDraft("");
    setMemoryKindDraft("fact");
    setTeamChatsDraft(null);
    setEditingMemoryId(null);
    void loadMemories();
  };

  // Resolves to the memory an edit changed; null for an add, or a failure.
  const saveMemory = async (): Promise<{ id: string; content: string } | null> => {
    const content = memoryDraft.trim();
    if (!content || isSavingMemory) return null;
    setIsSavingMemory(true);
    setMemoryError(null);
    try {
      await saveMemoryRequest(
        { id: editingMemoryId, content, kind: memoryKindDraft, teamChats: team ? newInTeamChats : undefined },
        tr("Unable to save memory"),
      );
      setMemoryDraft("");
      setMemoryKindDraft("fact");
      setTeamChatsDraft(null);
      setEditingMemoryId(null);
      await loadMemories();
      return editingMemoryId ? { id: editingMemoryId, content } : null;
    } catch (err) {
      setMemoryError(errorMessage(err, tr("Unable to save memory.")));
      return null;
    } finally {
      setIsSavingMemory(false);
    }
  };

  // promoteMemoryToProject MOVES one personal memory into a project's team
  // learnings (Item D5; see memoriesApi.promoteMemory).
  const promoteMemoryToProject = async (id: string, projectID: string) => {
    setMemoryError(null);
    try {
      await promoteMemory(id, projectID, tr("Unable to move that memory to team learnings"));
      setPromoteMemoryId(null);
      await loadMemories();
    } catch (err) {
      setMemoryError(errorMessage(err, tr("Unable to move that memory to team learnings.")));
    }
  };

  // Resolves to whether the memory is gone.
  const deleteMemory = async (id: string): Promise<boolean> => {
    setMemoryError(null);
    try {
      await deleteMemoryRequest(id, tr("Unable to delete memory"));
      setMemories((prev) => prev.filter((m) => m.id !== id));
      if (editingMemoryId === id) cancelEdit();
      return true;
    } catch (err) {
      setMemoryError(errorMessage(err, tr("Unable to delete memory.")));
      return false;
    }
  };

  // Partial update for the #515 controls (pin/unpin, retire/restore, expiry).
  const patchMemory = async (id: string, patch: MemoryPatch) => {
    setMemoryError(null);
    try {
      await patchMemoryRequest(id, patch, tr("Unable to update memory"));
      await loadMemories();
    } catch (err) {
      setMemoryError(errorMessage(err, tr("Unable to update memory.")));
    }
  };

  // Puts a memory in the draft for editing.
  const editMemory = (memory: UserMemory) => {
    setEditingMemoryId(memory.id);
    setMemoryDraft(memory.content);
    setMemoryKindDraft(memory.kind ?? "fact");
  };

  const cancelEdit = () => {
    setEditingMemoryId(null);
    setMemoryDraft("");
    setMemoryKindDraft("fact");
  };

  return {
    memories,
    injectionCap,
    team,
    chatUse,
    memoryManagerOpen,
    setMemoryManagerOpen,
    memoryView,
    setMemoryView,
    promoteMemoryId,
    setPromoteMemoryId,
    memoryDraft,
    setMemoryDraft,
    memoryKindDraft,
    setMemoryKindDraft,
    teamChatsByDefault,
    newInTeamChats,
    setNewInTeamChats: setTeamChatsDraft,
    editingMemoryId,
    memoryError,
    isLoadingMemories,
    isSavingMemory,
    loadMemories,
    openMemoryManager,
    saveMemory,
    promoteMemoryToProject,
    deleteMemory,
    patchMemory,
    editMemory,
    cancelEdit,
  };
}

export type ChatMemories = ReturnType<typeof useChatMemories>;
