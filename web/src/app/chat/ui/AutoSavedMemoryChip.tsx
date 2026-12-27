import { t as tr } from "@/app/lib/i18n";
// AutoSavedMemoryChip — a memory fleet saved without asking (ADR-0128), said
// on the reply it followed, with Edit and Undo. Edit corrects the wording in
// place. Undo deletes the memory and records it as dismissed, so it is not
// suggested again.

import { useEffect, useRef, useState } from "react";
import { errorMessage } from "@/app/shared/lib/errorMessage";
import { MemoriesApiError, patchMemory, undoAutoSavedMemory } from "@/app/shared/lib/memoriesApi";
import { sendToSignIn } from "@/app/shared/lib/sessionExpired";
import { Button } from "@/components/ui/button";
import { Textarea } from "@/components/ui/textarea";
import type { AutoSavedMemory } from "./history";
import { Icon } from "./Icon";

// The longest memory the server keeps whole.
const MAX_MEMORY_CHARS = 4000;

export function AutoSavedMemoryChip({
  memory,
  onUndone,
  onEdited,
}: {
  memory: AutoSavedMemory;
  onUndone: () => void;
  onEdited: (content: string) => void;
}) {
  const [busy, setBusy] = useState(false);
  // The new wording while it is being edited; null otherwise.
  const [draft, setDraft] = useState<string | null>(null);
  // "gone" is a 404: the memory was already undone or deleted elsewhere, so
  // there is nothing to retry.
  const [problem, setProblem] = useState<{ text: string; gone?: boolean } | null>(null);

  const editing = draft !== null;
  const fieldRef = useRef<HTMLTextAreaElement | null>(null);
  const editRef = useRef<HTMLButtonElement | null>(null);
  const undoRef = useRef<HTMLButtonElement | null>(null);
  const undoneRef = useRef<HTMLSpanElement | null>(null);
  // Where the keyboard focus goes once the control that had it is gone. Set
  // only when that control was in use, so a late answer never takes the focus
  // from the composer.
  const focusNext = useRef<"field" | "edit" | "undone" | null>(null);
  useEffect(() => {
    const target = { field: fieldRef, edit: editRef, undone: undoneRef }[focusNext.current ?? "field"];
    if (focusNext.current === null || !target.current) return;
    focusNext.current = null;
    target.current.focus();
  });

  const run = async (fallback: string, gone: string, work: () => Promise<void>) => {
    if (busy) return;
    setBusy(true);
    setProblem(null);
    try {
      await work();
    } catch (err) {
      const status = err instanceof MemoriesApiError ? err.status : 0;
      if (status === 401) setProblem({ text: sendToSignIn() });
      else if (status === 404) {
        setDraft(null);
        setProblem({ text: gone, gone: true });
      } else setProblem({ text: errorMessage(err, fallback) });
    } finally {
      setBusy(false);
    }
  };

  const undo = () => {
    // Capture focus before run() sets busy=true and disables the button:
    // disabling a focused button drops focus to document.body while the
    // request is in flight, so check both activeElement === undoRef and a
    // body-fallback when Undo initiated the call (still never stealing focus
    // if the user moved to the composer).
    const startedFromUndo = document.activeElement === undoRef.current;
    return run(tr("Unable to undo"), tr("Nothing to undo: this memory was already removed."), async () => {
      await undoAutoSavedMemory(memory.id, tr("Unable to undo"));
      if (
        document.activeElement === undoRef.current ||
        (startedFromUndo && (document.activeElement === null || document.activeElement === document.body))
      ) {
        focusNext.current = "undone";
      }
      onUndone();
    });
  };

  const closeEdit = () => {
    if (fieldRef.current?.form?.contains(document.activeElement)) focusNext.current = "edit";
    setDraft(null);
    setProblem(null);
  };

  const content = draft?.trim() ?? "";
  const save = () => {
    if (!content || busy) return;
    if (content === memory.content) {
      closeEdit();
      return;
    }
    void run(tr("Unable to update memory"), tr("This memory was already removed."), async () => {
      await patchMemory(memory.id, { content }, tr("Unable to update memory"));
      onEdited(content);
      closeEdit();
    });
  };

  return (
    <div
      data-testid="auto-saved-memory"
      className="flex flex-wrap items-center gap-x-2 gap-y-1 text-[0.75rem] leading-[1.5] text-[var(--color-card-text-muted)]"
    >
      <span className="flex min-w-0 items-start gap-1.5">
        <Icon name="brain" className="mt-0.5 size-3.5 shrink-0" />
        <span className={`min-w-0 ${memory.undone ? "line-through" : ""}`}>
          {memory.teamChats
            ? tr("Saved to memory, for team chats too: {0}", [memory.content])
            : tr("Saved to memory: {0}", [memory.content])}
        </span>
      </span>
      {memory.undone ? (
        <span ref={undoneRef} tabIndex={-1} role="status" className="outline-none">
          {tr("Undone")}
        </span>
      ) : problem?.gone || editing ? null : (
        <>
          <Button
            ref={editRef}
            size="xs"
            variant="link"
            className="hit-area-touch px-0"
            disabled={busy}
            onClick={() => {
              focusNext.current = "field";
              setProblem(null);
              setDraft(memory.content);
            }}
          >
            {tr("Edit")}
          </Button>
          <Button
            ref={undoRef}
            size="xs"
            variant="link"
            className="hit-area-touch px-0"
            disabled={busy}
            onClick={() => void undo()}
          >
            {tr("Undo")}
          </Button>
        </>
      )}
      {editing && !memory.undone ? (
        <form
          className="grid w-full gap-1.5"
          onSubmit={(e) => {
            e.preventDefault();
            save();
          }}
        >
          <Textarea
            ref={fieldRef}
            aria-label={tr("Memory text")}
            rows={2}
            maxLength={MAX_MEMORY_CHARS}
            className="min-h-0 text-[0.8125rem] any-pointer-coarse:text-base"
            value={draft}
            readOnly={busy}
            onChange={(e) => setDraft(e.target.value)}
            onKeyDown={(e) => {
              // Enter that picks a word in an input method is not a save.
              if (e.key === "Enter" && !e.shiftKey && !e.nativeEvent.isComposing) {
                e.preventDefault();
                save();
              } else if (e.key === "Escape" && !e.nativeEvent.isComposing) {
                e.preventDefault();
                if (!busy) closeEdit();
              }
            }}
          />
          <span className="flex items-center gap-1.5">
            <Button type="submit" size="xs" variant="secondary" className="hit-area-touch" disabled={busy || !content}>
              {busy ? tr("Saving...") : tr("Save")}
            </Button>
            <Button type="button" size="xs" variant="ghost" className="hit-area-touch" disabled={busy} onClick={closeEdit}>
              {tr("Cancel")}
            </Button>
          </span>
        </form>
      ) : null}
      {problem ? <span role="alert">{problem.text}</span> : null}
    </div>
  );
}
