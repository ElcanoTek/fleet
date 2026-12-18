import { t as tr } from "@/app/lib/i18n";
import { useMemo, useRef, useState, type RefObject } from "react";
import { createPortal } from "react-dom";
import { CloseButton } from "./CloseButton";
import { Icon } from "./Icon";
import {
  orchestratorApi,
  type PromptLibraryItem,
  type PromptLibraryWrite,
} from "@/app/shared/lib/orchestratorApi";
import { isFormPrompt, PromptLibraryForm } from "./PromptLibraryForm";
import { PageMemoryProvider } from "@/app/shared/hooks/usePageMemory";
import { useDialogA11y } from "./useDialogA11y";
import { ConfirmDialog } from "./ConfirmDialog";
import { errorMessage } from "@/app/shared/lib/errorMessage";
import { saveBlob } from "@/app/shared/lib/downloadFile";

// Not on the shared DialogShell (the B-2 pass), deliberately: this is the
// full-bleed "sheet" shape, not a centred panel — it portals to <body>, fills
// the viewport below sm:, carries its own header bar and a backdrop that is
// not click-to-dismiss, and traps Tab through useDialogA11y. Its panel is
// already opaque (--color-surface-1), which is the defect that pass fixed, so
// moving it onto the shell would only buy props that switch the shell's
// defaults back off. PromptLibrary, DownloadChatDialog and SavePromptDialog
// share this shape with each other.

type Props = {
  currentText: string;
  // onInsert receives the entry's content and its display name. The name lets a
  // caller label what it just inserted — the task form seeds an empty Title
  // from it, so picking "Reklaim daily health scan" out of the library names
  // the task as well as filling its prompt. Callers with nowhere to put a name
  // (chat's composer) simply ignore the second argument. For a form prompt
  // (PromptLibraryForm) the content is the rendered template — or the raw
  // template, from "Insert raw prompt" — never the YAML file itself.
  onInsert: (content: string, name?: string) => void;
  compact?: boolean;
  // Optional custom trigger renderer so callers like Composer can keep the
  // dialog mounted while placing the trigger button inside an overflow menu.
  renderTrigger?: (openLibrary: () => void) => React.ReactNode;
  // Optional element to return focus to when the dialog closes.
  returnFocusRef?: RefObject<HTMLElement | null>;
};

const FIELD =
  "w-full rounded-md border border-[var(--color-border)] bg-[var(--color-surface-2)] px-3 py-2 text-sm text-[var(--color-text-primary)] outline-none placeholder:text-[var(--color-text-muted)] focus:border-[var(--color-accent)]";

const emptyDraft = (content = ""): PromptLibraryWrite => ({
  name: "",
  description: "",
  content,
  visibility: "private",
});

export function PromptLibrary({
  currentText,
  onInsert,
  compact = false,
  renderTrigger,
  returnFocusRef,
}: Props) {
  const [open, setOpen] = useState(false);
  const [items, setItems] = useState<PromptLibraryItem[]>([]);
  const [selectedID, setSelectedID] = useState<string | null>(null);
  const [query, setQuery] = useState("");
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [editing, setEditing] = useState(false);
  const [draft, setDraft] = useState<PromptLibraryWrite>(emptyDraft());
  const [saving, setSaving] = useState(false);
  const modalRef = useRef<HTMLDivElement | null>(null);
  const searchRef = useRef<HTMLInputElement | null>(null);

  useDialogA11y(open, modalRef, () => setOpen(false), {
    initialFocusRef: searchRef,
    returnFocusRef,
  });

  const load = async () => {
    setLoading(true);
    setError(null);
    try {
      const next = await orchestratorApi.prompts();
      setItems(next);
      setSelectedID((id) =>
        id && next.some((p) => p.id === id) ? id : (next[0]?.id ?? null),
      );
    } catch (err) {
      setError(
        errorMessage(err, tr("Could not load prompt library")),
      );
    } finally {
      setLoading(false);
    }
  };

  const visible = useMemo(() => {
    const q = query.trim().toLowerCase();
    if (!q) return items;
    return items.filter((p) =>
      `${p.name}\n${p.description ?? ""}\n${p.path ?? ""}`
        .toLowerCase()
        .includes(q),
    );
  }, [items, query]);
  const selected = items.find((p) => p.id === selectedID) ?? null;

  const beginNew = () => {
    setSelectedID(null);
    setDraft(emptyDraft(currentText));
    setEditing(true);
    setError(null);
  };

  const beginEdit = () => {
    if (!selected || selected.read_only || !selected.owned_by_caller) return;
    setDraft({
      name: selected.name,
      description: selected.description ?? "",
      content: selected.content,
      visibility: selected.visibility,
    });
    setEditing(true);
    setError(null);
  };

  const beginClone = () => {
    if (!selected) return;
    setSelectedID(null);
    setDraft({
      name:
        selected.read_only || !selected.owned_by_caller
          ? tr("{0} (Custom)", [selected.name])
          : tr("{0} (Copy)", [selected.name]),
      description: selected.description ?? "",
      content: selected.content,
      visibility: selected.visibility === "workspace" ? "workspace" : "private",
    });
    setEditing(true);
    setError(null);
  };

  const save = async () => {
    setSaving(true);
    setError(null);
    try {
      if (selected && !selected.read_only)
        await orchestratorApi.updatePrompt(selected.id, draft);
      else await orchestratorApi.createPrompt(draft);
      setEditing(false);
      await load();
    } catch (err) {
      setError(errorMessage(err, tr("Could not save prompt")));
    } finally {
      setSaving(false);
    }
  };

  // Delete asks first in the app's own confirm (not window.confirm, which is
  // the browser's unstyled, tab-blocking dialog), rendered inside this sheet so
  // it stacks above it and its Tab/Escape take precedence (useDialogA11y).
  const [confirmDelete, setConfirmDelete] = useState<PromptLibraryItem | null>(null);
  const [deleting, setDeleting] = useState(false);
  const remove = () => {
    if (!selected || !selected.owned_by_caller || selected.read_only) return;
    setConfirmDelete(selected);
  };
  const confirmRemove = async () => {
    if (!confirmDelete) return;
    setDeleting(true);
    try {
      await orchestratorApi.deletePrompt(confirmDelete.id);
      setConfirmDelete(null);
      await load();
    } catch (err) {
      setConfirmDelete(null);
      setError(errorMessage(err, tr("Could not delete prompt")));
    } finally {
      setDeleting(false);
    }
  };

  const exportLibrary = () => {
    const payload = {
      format: "fleet-prompt-library",
      version: 1,
      exported_at: new Date().toISOString(),
      prompts: items,
    };
    saveBlob(
      new Blob([JSON.stringify(payload, null, 2)], { type: "application/json" }),
      `fleet-prompts-${new Date().toISOString().slice(0, 10)}.json`,
    );
  };

  const openLibrary = () => {
    setOpen(true);
    void load();
  };

  return (
    <>
      {renderTrigger ? (
        renderTrigger(openLibrary)
      ) : (
        <button
          type="button"
          aria-label={tr("Open prompt library")}
          // Styled hover/focus tooltip (the app's data-tip system) instead of a
          // native title, matching the composer's other tool buttons. Only in
          // compact (icon-only) mode — the full button already shows the label.
          data-tip-top={compact ? tr("Prompt library: reuse prompts") : undefined}
          className={
            compact
              ? "relative inline-flex h-[1.95rem] w-[1.95rem] shrink-0 items-center justify-center rounded-[var(--radius-md)] text-[var(--color-text-secondary)] transition hover:bg-[color-mix(in_srgb,var(--color-accent)_12%,transparent)] hover:text-[var(--color-text-primary)] focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)]"
              : "btn btn-secondary btn-small"
          }
          onClick={openLibrary}
        >
          <Icon name="book" className="size-4" />
          {!compact ? (
            <span style={{ marginLeft: 6 }}>{tr("Prompt library")}</span>
          ) : null}
        </button>
      )}

      {open
        ? createPortal(
            // Portalled to <body>: the composer sits inside transform-animated
            // ancestors, and position:fixed resolves against the nearest
            // transformed box — which used to shove this dialog half off-screen.
            // A form prompt's answers are kept while the picker is open, so
            // looking at another prompt and coming back finds them; closing
            // the picker forgets them (PromptLibraryForm's keepAs).
            <PageMemoryProvider>
              <div
                className="fixed inset-0 z-[1200] flex items-center justify-center bg-[var(--color-overlay-strong)] p-0 sm:p-4"
                role="dialog"
                aria-modal="true"
                aria-label={tr("Prompt library")}
              >
                <div
                  ref={modalRef}
                  className="flex h-[100dvh] w-full flex-col overflow-hidden border border-[var(--color-border-strong)] bg-[var(--color-surface-1)] shadow-2xl sm:h-[min(46rem,92vh)] sm:w-[min(68rem,96vw)] sm:rounded-xl"
                >
                  {/* Below sm the actions take a line of their own (w-full)
                      under the title line, which keeps the close; from sm the
                      row does not wrap, so the close never leaves its corner
                      and the actions wrap within their group instead
                      (docs/WEB-UI-RULES.md, "Heading rows"). */}
                  <div className="flex flex-wrap items-center gap-3 border-b border-[var(--color-border)] bg-[var(--gradient-surface-panel)] px-4 py-3 sm:flex-nowrap">
                    <span
                      aria-hidden="true"
                      className="flex h-9 w-9 shrink-0 items-center justify-center rounded-[var(--radius-md)] bg-[color-mix(in_srgb,var(--color-accent)_16%,transparent)] text-[var(--color-accent)]"
                    >
                      <Icon name="book" className="size-4.5" />
                    </span>
                    {/* Our words: the title wraps between them and is never
                        narrower than its longest one, so it is not cut short. */}
                    <h2 className="m-0 flex-1 text-base font-semibold text-[var(--color-text-primary)]">
                      {tr("Prompt library")}
                    </h2>
                    {/* The close stays pinned to the title row (top-right) even when
                    the action buttons wrap to a second row on phones. */}
                    <CloseButton
                      className="order-3"
                      label={tr("Close prompt library")}
                      onClick={() => setOpen(false)}
                    />
                    <div className="order-4 flex w-full flex-wrap items-center gap-2 sm:order-2 sm:w-auto">
                      <button
                        type="button"
                        className="btn btn-secondary btn-small"
                        disabled={items.length === 0}
                        onClick={exportLibrary}
                      >
                        {tr("Back up JSON")}
                      </button>
                      <button
                        type="button"
                        className="btn btn-primary btn-small"
                        onClick={beginNew}
                      >
                        {tr("New prompt")}
                      </button>
                    </div>
                  </div>

                  {error ? (
                    <div className="mx-4 mt-3 rounded-md bg-[color-mix(in_srgb,var(--color-danger)_12%,transparent)] px-3 py-2 text-sm text-[var(--color-danger)]">
                      {error}
                    </div>
                  ) : null}

                  <div className="grid min-h-0 flex-1 grid-cols-1 grid-rows-[minmax(10rem,38%)_minmax(0,1fr)] md:grid-cols-[19rem_minmax(0,1fr)] md:grid-rows-1">
                    <div className="flex min-h-0 flex-col border-b border-[var(--color-border)] p-3 md:border-b-0 md:border-r">
                      <input
                        ref={searchRef}
                        type="search"
                        aria-label={tr("Search prompts")}
                        placeholder={tr("Search prompts…")}
                        className={`${FIELD} mb-2`}
                        value={query}
                        onChange={(e) => setQuery(e.target.value)}
                      />
                      <div className="min-h-0 flex-1 overflow-y-auto">
                        {loading ? (
                          <p className="p-2 text-sm text-[var(--color-text-muted)]">
                            {tr("Loading…")}
                          </p>
                        ) : null}
                        {!loading && visible.length === 0 ? (
                          <p className="p-2 text-sm text-[var(--color-text-muted)]">
                            {tr("No matching prompts.")}
                          </p>
                        ) : null}
                        {visible.map((p) => {
                          const kind =
                            p.source === "git"
                              ? "git"
                              : p.visibility === "workspace"
                                ? "workspace"
                                : "private";
                          return (
                            <button
                              key={p.id}
                              type="button"
                              className={`mb-1 flex w-full items-start gap-2.5 rounded-lg border px-3 py-2 text-left transition ${selectedID === p.id ? "border-[var(--color-accent)] bg-[color-mix(in_srgb,var(--color-accent)_10%,transparent)]" : "border-transparent hover:bg-[var(--color-surface-2)]"}`}
                              onClick={() => {
                                setSelectedID(p.id);
                                setEditing(false);
                              }}
                            >
                              <span
                                aria-hidden="true"
                                className={`mt-0.5 flex h-6 w-6 shrink-0 items-center justify-center rounded-md ${kind === "git" ? "bg-[color-mix(in_srgb,var(--color-accent)_16%,transparent)] text-[var(--color-accent)]" : kind === "workspace" ? "bg-[var(--color-status-assigned-bg)] text-[var(--color-status-assigned-fg)]" : "bg-[var(--color-overlay-soft)] text-[var(--color-text-muted)]"}`}
                              >
                                <Icon
                                  name={
                                    kind === "git"
                                      ? "layers"
                                      : kind === "workspace"
                                        ? "briefcase"
                                        : "lock"
                                  }
                                  className="size-3.5"
                                />
                              </span>
                              <span className="min-w-0 flex-1">
                                <span className="block truncate text-sm font-medium text-[var(--color-text-primary)]">
                                  {p.name}
                                </span>
                                {p.description ? (
                                  <span className="mt-0.5 block truncate text-xs text-[var(--color-text-secondary)]">
                                    {p.description}
                                  </span>
                                ) : null}
                                <span className="mt-0.5 flex items-center gap-1.5 text-[0.68rem] uppercase tracking-wide text-[var(--color-text-muted)]">
                                  {/* shrink-0 + nowrap: beside a long path these two
                                      labels used to be squeezed until "· Form"
                                      broke over two lines. The path truncates. */}
                                  <span className="shrink-0 whitespace-nowrap">
                                    {kind === "git"
                                      ? <span translate="no">Git</span>
                                      : kind === "workspace"
                                        ? tr("Workspace")
                                        : tr("Private\u0004prompt")}
                                  </span>
                                  {isFormPrompt(p) ? <span className="shrink-0 whitespace-nowrap">{tr("· Form")}</span> : null}
                                  {p.path ? (
                                    <span className="truncate normal-case tracking-normal">
                                      {p.path}
                                    </span>
                                  ) : null}
                                </span>
                              </span>
                            </button>
                          );
                        })}
                      </div>
                    </div>

                    <div className="min-h-0 overflow-y-auto p-4">
                      {editing ? (
                        <div className="grid gap-3">
                          <label className="grid gap-1 text-sm">
                            {tr("Name")}
                            <input
                              className={FIELD}
                              maxLength={120}
                              value={draft.name}
                              onChange={(e) =>
                                setDraft({ ...draft, name: e.target.value })
                              }
                            />
                          </label>
                          <label className="grid gap-1 text-sm">
                            {tr("Description")}{" "}
                            <span className="text-xs text-[var(--color-text-muted)]">
                              {tr("Optional — helps teammates find it.")}
                            </span>
                            <input
                              className={FIELD}
                              maxLength={1024}
                              value={draft.description}
                              onChange={(e) =>
                                setDraft({
                                  ...draft,
                                  description: e.target.value,
                                })
                              }
                            />
                          </label>
                          <label className="grid gap-1 text-sm">
                            {tr("Prompt")}
                            <textarea
                              className={`${FIELD} min-h-64 font-mono text-xs`}
                              value={draft.content}
                              onChange={(e) =>
                                setDraft({ ...draft, content: e.target.value })
                              }
                            />
                          </label>
                          <label className="flex items-center gap-2 text-sm">
                            <input
                              type="checkbox"
                              checked={draft.visibility === "workspace"}
                              onChange={(e) =>
                                setDraft({
                                  ...draft,
                                  visibility: e.target.checked
                                    ? "workspace"
                                    : "private",
                                })
                              }
                            />{" "}
                            {tr("Share with this workspace")}
                          </label>
                          <div className="flex justify-end gap-2">
                            <button
                              type="button"
                              className="btn btn-secondary"
                              onClick={() => setEditing(false)}
                            >
                              {tr("Cancel")}</button>
                            <button
                              type="button"
                              className="btn btn-primary"
                              disabled={
                                saving ||
                                !draft.name.trim() ||
                                !draft.content.trim()
                              }
                              onClick={() => void save()}
                            >
                              {saving ? tr("Saving…") : tr("Save prompt")}
                            </button>
                          </div>
                        </div>
                      ) : selected ? (
                        <div className="flex min-h-full flex-col">
                          <div className="flex flex-wrap items-start justify-between gap-3">
                            {/* The prompt's name and description are values: at
                                most the row's width, so only a word wider than
                                the row breaks (docs/WEB-UI-RULES.md, "Heading rows"). */}
                            <div className="max-w-full">
                              <h3 className="m-0 text-lg font-semibold text-[var(--color-text-primary)]">
                                {selected.name}
                              </h3>
                              <p className="mt-1 text-sm text-[var(--color-text-muted)]">
                                {selected.description || tr("No description")}
                              </p>
                            </div>
                            <div className="flex gap-2">
                              <button
                                type="button"
                                className="btn btn-secondary btn-small"
                                onClick={beginClone}
                              >
                                {selected.read_only || !selected.owned_by_caller
                                  ? tr("Clone & edit")
                                  : tr("Duplicate")}
                              </button>
                              {!selected.read_only && selected.owned_by_caller ? (
                                <button
                                  type="button"
                                  className="btn btn-secondary btn-small"
                                  onClick={beginEdit}
                                >
                                  {tr("Edit")}
                                </button>
                              ) : null}
                              {!selected.read_only && selected.owned_by_caller ? (
                                <button
                                  type="button"
                                  className="btn btn-danger btn-small"
                                  onClick={remove}
                                >
                                  {tr("Delete")}
                                </button>
                              ) : null}
                            </div>
                          </div>
                          {isFormPrompt(selected) ? (
                            // A form prompt shows its form where a plain entry
                            // shows its text. Keyed by id so picking another
                            // form starts from that form's own defaults (or
                            // what was typed into it earlier while open).
                            <PromptLibraryForm
                              key={selected.id}
                              keepAs={selected.id}
                              prompt={selected}
                              note={tr("Tracked in {0}", [selected.path])}
                              onUse={(text) => {
                                onInsert(text, selected.name);
                                setOpen(false);
                              }}
                            />
                          ) : (
                            <>
                              <pre className="mt-3 min-h-0 flex-1 overflow-auto whitespace-pre-wrap rounded-lg border border-[var(--color-border)] bg-[var(--color-surface-2)] p-3 text-xs text-[var(--color-text-secondary)]">
                                {selected.content}
                              </pre>
                              <div className="mt-3 flex items-center justify-between gap-3">
                                <span className="text-xs text-[var(--color-text-muted)]">
                                  {selected.read_only
                                    ? tr("Tracked in {0}", [selected.path])
                                    : selected.visibility === "workspace"
                                      ? selected.owner_deleted
                                        ? tr("Shared by a deleted account")
                                        : tr("Shared by {0}", [selected.owner_username])
                                      : tr("Only you can see this prompt")}
                                </span>
                                <button
                                  type="button"
                                  className="btn btn-primary"
                                  onClick={() => {
                                    onInsert(selected.content, selected.name);
                                    setOpen(false);
                                  }}
                                >
                                  <Icon
                                    name="arrow-up"
                                    className="mr-1.5 size-3.5 rotate-90"
                                  />
                                  {tr("Use prompt")}
                                </button>
                              </div>
                            </>
                          )}
                        </div>
                      ) : (
                        <div className="flex h-full flex-col items-center justify-center gap-2 text-sm text-[var(--color-text-muted)]">
                          <Icon name="book" className="size-8 opacity-40" />
                          <span>{tr("Choose a prompt on the left, or create one.")}</span>
                          <button
                            type="button"
                            className="btn btn-secondary btn-small"
                            onClick={beginNew}
                          >
                            {tr("New prompt")}
                          </button>
                        </div>
                      )}
                    </div>
                  </div>
                </div>
                <ConfirmDialog
                  open={confirmDelete !== null}
                  title={tr("Delete prompt")}
                  message={tr("Delete “{0}”?", [confirmDelete?.name ?? ""])}
                  confirmLabel={deleting ? tr("Deleting…") : tr("Delete")}
                  busy={deleting}
                  onConfirm={() => void confirmRemove()}
                  onCancel={() => setConfirmDelete(null)}
                />
              </div>
            </PageMemoryProvider>,
            document.body,
          )
        : null}
    </>
  );
}
