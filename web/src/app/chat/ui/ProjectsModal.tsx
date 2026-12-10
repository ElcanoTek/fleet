import { rich } from "@/app/lib/i18n/rich";
import { t as tr } from "@/app/lib/i18n";
import { useCallback, useEffect, useState } from "react";
import { getBootstrap } from "@/app/lib/bootstrap";
import { Link } from "@/app/lib/Link";
import { CloseButton } from "@/app/shared/ui/CloseButton";
import { DialogShell } from "@/app/shared/ui/DialogShell";
import { ConfirmDialog } from "./ConfirmDialog";
import { responseErrorText } from "@/app/lib/responseError";
import { errorMessage } from "@/app/shared/lib/errorMessage";
import { useDisabledKeepsFocus } from "@/hooks/use-disabled-keeps-focus";
import { fetchMe, type Me } from "@/app/shared/lib/account";

// Projects / Spaces modal (#509): create/edit shared team workspaces — the
// binding object for standing instructions, curated connectors, default
// persona/model, shared memory, and team membership. Conversations started
// from here inherit the project's context automatically. Self-contained: owns
// its own fetching against the /api/projects proxies.

export type Project = {
  id: string;
  owner_email: string;
  name: string;
  instructions?: string;
  team_id?: string;
  default_persona?: string;
  default_model?: string;
  mcp_servers: string[];
  // Pinned floats the project to the top of the rail's Projects section
  // (owner-only toggle, from the rail's project kebab).
  pinned?: boolean;
  created_at: number;
  updated_at: number;
};

// The caller's own team, from /api/me (#1157, shared/lib/account). "Share with my team" is
// meaningless without one, so the teamless state says where teams are managed
// instead of rendering a control that could only 400.
//
// It used to offer to CREATE a team inline, with copy telling teammates to
// "join the same name" — a path the server refuses (ADR-0047: joining is
// admin-granted; an existing name returns 409). Team creation is a
// once-per-account act with two surfaces that already own it (Settings → Team
// for your own, Settings → Admin → Users for anyone's); this modal is now
// display-only about teams, so there is nothing here to type and nothing to
// get wrong.

type ProjectMemory = {
  id: string;
  content: string;
  kind?: string;
  user_email?: string;
  retired_at?: number;
};

export function ProjectsModal({
  userEmail,
  onClose,
  onStartChat,
  initialCreate,
  initialSelectedId,
  onNewProject,
  onEditProject,
}: {
  userEmail: string;
  onClose: () => void;
  onStartChat: (projectID: string) => void;
  // Open straight into the create form (the rail's + button). The modal
  // mounts fresh per open, so useState initializers are enough.
  initialCreate?: boolean;
  // Open with this project pre-selected (the rail kebab's "Edit project…").
  initialSelectedId?: string;
  // The app's one New project dialog (B27) and per-project settings dialog
  // (B26–B31). When given, "New project" and "Edit" hand off to them instead
  // of this modal's inline form, so a project is created and configured the
  // same way — with the same "Only you / <team>" choice — from every entry
  // point. Without them (standalone use) the inline form still works.
  onNewProject?: () => void;
  onEditProject?: (projectID: string) => void;
}) {
  const [projects, setProjects] = useState<Project[]>([]);
  const [selectedId, setSelectedId] = useState<string | null>(initialSelectedId ?? null);
  // The learnings read for each project opened here. A read lands under its
  // own project, so one answering after another project was opened neither
  // shows under it nor lets Remove act there; until a project's first read
  // answers, its learnings show as loading.
  const [memoriesBy, setMemoriesBy] = useState<Record<string, ProjectMemory[]>>({});
  const memories = selectedId ? memoriesBy[selectedId] : undefined;
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  // null = the team read has not resolved yet. The share control renders
  // nothing until it does, so a slow read can never flash the wrong state
  // (the "create a team" prompt for someone who has one, or vice versa).
  const [me, setMe] = useState<Me | null>(null);

  // Draft form state (create or edit).
  const [editing, setEditing] = useState(Boolean(initialCreate));
  const [name, setName] = useState("");
  const [instructions, setInstructions] = useState("");
  const [teamShared, setTeamShared] = useState(false);
  // A team learning being written, per project: the rows take turns being
  // open, and a learning typed under one project must neither show nor be
  // added under another (#2105 QA). Kept while the dialog is open.
  const [memoryDrafts, setMemoryDrafts] = useState<Record<string, string>>({});
  const memoryDraft = selectedId ? (memoryDrafts[selectedId] ?? "") : "";
  const setMemoryDraft = (value: string) => {
    if (selectedId) setMemoryDrafts((drafts) => ({ ...drafts, [selectedId]: value }));
  };
  // The projects with a learning being added: Add is not offered again for
  // one until its answer is in.
  const [adding, setAdding] = useState<ReadonlySet<string>>(() => new Set());
  // The two confirms this surface used to hand to window.confirm(). Copy
  // unchanged; only the dialog is now part of the app.
  const [confirmUnshare, setConfirmUnshare] = useState(false);
  const [confirmDeleteId, setConfirmDeleteId] = useState<string | null>(null);

  const selected = projects.find((p) => p.id === selectedId) ?? null;
  const isOwner = selected ? selected.owner_email === userEmail : false;

  const load = useCallback(async () => {
    try {
      const res = await fetch("/api/projects", { cache: "no-store" });
      if (!res.ok) throw new Error(await responseErrorText(res, tr("Unable to load projects")));
      const data = (await res.json()) as { projects?: Project[] };
      setProjects(data.projects ?? []);
    } catch (err) {
      setError(errorMessage(err, tr("Unable to load projects.")));
    }
  }, []);

  // Non-fatal: an unreadable record leaves `me` null, and the modal still
  // works with the neutral copy, minus the team hint.
  const loadMe = useCallback(async () => {
    const record = await fetchMe();
    if (record) setMe(record);
  }, []);

  const loadMemories = useCallback(async (id: string) => {
    let read: ProjectMemory[] = [];
    try {
      const res = await fetch(`/api/projects/${encodeURIComponent(id)}/memories`, { cache: "no-store" });
      if (!res.ok) throw new Error(await responseErrorText(res, tr("Unable to load memories")));
      const data = (await res.json()) as { memories?: ProjectMemory[] };
      read = data.memories ?? [];
    } catch {
      read = [];
    }
    setMemoriesBy((by) => ({ ...by, [id]: read }));
  }, []);

  useEffect(() => {
    let cancelled = false;
    queueMicrotask(() => {
      if (!cancelled) {
        void load();
        void loadMe();
      }
    });
    return () => {
      cancelled = true;
    };
  }, [load, loadMe]);

  useEffect(() => {
    if (!selectedId) return;
    let cancelled = false;
    queueMicrotask(() => {
      if (!cancelled) void loadMemories(selectedId);
    });
    return () => {
      cancelled = true;
    };
  }, [selectedId, loadMemories]);

  const openEditor = (p: Project | null) => {
    setEditing(true);
    setName(p?.name ?? "");
    setInstructions(p?.instructions ?? "");
    setTeamShared(!!p?.team_id);
    setSelectedId(p?.id ?? null);
  };

  // Turning sharing OFF unshares every chat members shared into the project
  // (and unfiles the ones that are theirs). The project home says so in red
  // beside its checkbox; this one PATCHed the identical body and said nothing,
  // so Save asks first — in the app, not through the browser.
  const wasShared = Boolean(projects.find((p) => p.id === selectedId)?.team_id);
  const unsharing = Boolean(selectedId) && wasShared && !teamShared;

  const save = async () => {
    if (busy || !name.trim()) return;
    setBusy(true);
    setError(null);
    try {
      // team_shared is sent only when it CHANGED. Sent unconditionally it
      // re-resolved the audience server-side on every save, so an owner whose
      // own team had changed handed the project — and every team learning in
      // it — to their new team by renaming it. (The server now refuses to
      // re-point an already-shared project for the same reason; this keeps
      // the request honest about what the user asked for.)
      const patch: Record<string, unknown> = {
        name: name.trim(),
        instructions,
      };
      if (!selectedId || teamShared !== wasShared) patch.team_shared = teamShared;
      const body = JSON.stringify(patch);
      const res = selectedId
        ? await fetch(`/api/projects/${encodeURIComponent(selectedId)}`, {
            method: "PATCH",
            headers: { "Content-Type": "application/json" },
            body,
          })
        : await fetch("/api/projects", {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body,
          });
      if (!res.ok) throw new Error(await responseErrorText(res, tr("Unable to save project")));
      const p = (await res.json()) as Project;
      setEditing(false);
      setSelectedId(p.id);
      await load();
    } catch (err) {
      setError(errorMessage(err, tr("Unable to save project.")));
    } finally {
      setBusy(false);
    }
  };

  const remove = async (id: string) => {
    try {
      const res = await fetch(`/api/projects/${encodeURIComponent(id)}`, { method: "DELETE" });
      if (!res.ok) throw new Error(await responseErrorText(res, tr("Unable to delete project")));
      setSelectedId(null);
      await load();
    } catch (err) {
      setError(errorMessage(err, tr("Unable to delete project.")));
    }
  };

  const addMemory = async () => {
    const content = memoryDraft.trim();
    const projectId = selectedId;
    if (!content || !projectId || adding.has(projectId)) return;
    const sent = memoryDraft;
    const done = () =>
      setAdding((cur) => {
        const next = new Set(cur);
        next.delete(projectId);
        return next;
      });
    setAdding((cur) => new Set(cur).add(projectId));
    try {
      const res = await fetch(`/api/projects/${encodeURIComponent(projectId)}/memories`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ content }),
      });
      if (!res.ok) throw new Error(await responseErrorText(res, tr("Unable to add memory")));
      // Cleared for the project it was added to, unless typed in since.
      setMemoryDrafts((drafts) => (drafts[projectId] === sent ? { ...drafts, [projectId]: "" } : drafts));
      done();
      await loadMemories(projectId);
    } catch (err) {
      done();
      setError(errorMessage(err, tr("Unable to add memory.")));
    }
  };

  // Add waits for a learning being added; pressed from the keyboard, it
  // keeps the focus meanwhile.
  const addButton = useDisabledKeepsFocus({
    disabled: !memoryDraft.trim() || (selectedId !== null && adding.has(selectedId)),
    onClick: () => void addMemory(),
  });

  const deleteMemory = async (memID: string) => {
    if (!selectedId) return;
    try {
      const res = await fetch(`/api/projects/${encodeURIComponent(selectedId)}/memories/${encodeURIComponent(memID)}`, { method: "DELETE" });
      if (!res.ok) throw new Error(await responseErrorText(res, tr("Unable to remove memory")));
      await loadMemories(selectedId);
    } catch (err) {
      setError(errorMessage(err, tr("Unable to remove memory.")));
    }
  };

  return (
    <>
      {/* The opaque panel, the scrim and the dialog semantics come from the
          shared DialogShell — page content used to read straight through this
          modal, and that fix now lives in one place for every dialog. The two
          confirms below are siblings of the panel, not children of it: each
          paints its own layer above it. */}
      <DialogShell
        label={tr("Projects")}
        scrimLabel={tr("Close projects")}
        onDismiss={onClose}
        className="flex max-h-[88vh] max-w-[40rem] flex-col gap-4 overflow-hidden p-5"
      >
        <div className="flex items-start justify-between gap-3">
          <div>
            <h2 className="text-[1rem] font-semibold text-[var(--color-text-primary)]">{tr("Projects")}</h2>
            <p className="mt-1 text-[0.8125rem] leading-[1.5] text-[var(--color-text-secondary)]">
              {tr("Shared workspaces: standing instructions, shared memory, and defaults every chat in the project inherits.")}
            </p>
          </div>
          <CloseButton label={tr("Close projects")} onClick={onClose} />
        </div>

        {error ? (
          <div className="rounded-[0.75rem] border border-[var(--color-danger)] bg-[color-mix(in_srgb,var(--color-danger)_10%,transparent)] px-3 py-2 text-[0.75rem] text-[var(--color-danger)]">
            {error}
          </div>
        ) : null}

        {editing ? (
          <div className="grid gap-2">
            <input
              className="w-full rounded-[0.9rem] border border-[var(--color-border-strong)] bg-transparent px-3 py-2 text-[0.875rem] text-[var(--color-text-primary)] outline-none focus:border-[var(--color-accent)]"
              placeholder={tr("Project name")}
              value={name}
              onChange={(e) => setName(e.target.value)}
            />
            <textarea
              className="min-h-24 w-full resize-y rounded-[0.9rem] border border-[var(--color-border-strong)] bg-transparent px-3 py-2 text-[0.875rem] leading-[1.5] text-[var(--color-text-primary)] outline-none placeholder:text-[var(--color-text-muted)] focus:border-[var(--color-accent)]"
              placeholder={tr("Standing instructions every chat in this project follows…")}
              value={instructions}
              onChange={(e) => setInstructions(e.target.value)}
            />
            {me === null ? (
              // The team read has not landed. Render nothing rather than
              // guessing: either branch below would be a wrong-state flash.
              <p className="m-0 text-[0.8125rem] text-[var(--color-text-muted)]">{tr("Checking your team…")}</p>
            ) : !me.team_id ? (
              // No team → display-only. Where to fix it depends on who is
              // asking: most users on a fleet box ARE admins, so sending them
              // to ask someone else would be worse than useless. Where Auth
              // manages teams, nobody can fix it in Fleet.
              <p className="m-0 rounded-[0.75rem] border border-dashed border-[var(--color-border-strong)] px-3 py-2 text-[0.8125rem] leading-[1.5] text-[var(--color-text-secondary)]">
                {getBootstrap().centralAuth
                  ? tr("You’re not on a team yet. Teams are set in Auth by an administrator.")
                  : me.admin
                    ? tr("You’re not on a team yet. Add yourself to one in Settings → Admin → Users, or create one in Settings → Team.")
                    : tr("You’re not on a team yet. Ask an admin to add you in Settings → Admin → Users.")}
              </p>
            ) : (
              <div className="grid gap-1">
                <label className="flex items-center gap-2 text-[0.8125rem] text-[var(--color-text-secondary)]">
                  <input type="checkbox" checked={teamShared} onChange={(e) => setTeamShared(e.target.checked)} />
                  {tr("Share with my team (")}{me.team_id}{tr(") — members can chat in it and read/write its team learnings")}
                </label>
                <Link
                  href="/settings/team"
                  className="justify-self-start text-[0.72rem] text-[var(--color-text-muted)] underline hover:text-[var(--color-text-primary)]"
                >
                  {tr("Manage your team")}
                </Link>
              </div>
            )}
            <div className="flex items-center justify-end gap-2">
              <button type="button" className="rounded-[var(--radius-md)] border border-[var(--color-border-strong)] px-3 py-1.5 text-[0.75rem] text-[var(--color-text-secondary)] transition hover:bg-[var(--color-overlay-soft)]" onClick={() => setEditing(false)}>
                {tr("Cancel")}</button>
              <button
                type="button"
                className="rounded-[var(--radius-md)] bg-[var(--color-text-primary)] px-3 py-1.5 text-[0.75rem] font-medium text-[var(--color-surface-1)] transition hover:opacity-80 disabled:opacity-40"
                disabled={busy || !name.trim()}
                onClick={() => {
                  if (unsharing) {
                    setConfirmUnshare(true);
                    return;
                  }
                  void save();
                }}
              >
                {busy ? tr("Saving…") : selectedId ? tr("Save changes") : tr("Create project")}
              </button>
            </div>
          </div>
        ) : (
          <button type="button" className="self-start rounded-[var(--radius-md)] bg-[var(--color-text-primary)] px-3 py-1.5 text-[0.75rem] font-medium text-[var(--color-surface-1)] transition hover:opacity-80" onClick={() => (onNewProject ? onNewProject() : openEditor(null))}>
            {tr("New project")}
          </button>
        )}

        <div className="min-h-0 flex-1 overflow-y-auto pr-1">
          {projects.length === 0 && !editing ? (
            <p className="rounded-[0.9rem] border border-dashed border-[var(--color-border)] px-3 py-4 text-[0.8125rem] leading-[1.5] text-[var(--color-text-muted)]">
              {tr("No projects yet. A project is a shared workspace with its own instructions, memory, and chats.")}
            </p>
          ) : (
            <div className="grid gap-2">
              {projects.map((p) => (
                <div key={p.id} className={`rounded-[0.9rem] border p-3 ${p.id === selectedId ? "border-[var(--color-accent)]" : "border-[var(--color-border)]"} bg-[var(--color-overlay-soft)]`}>
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <button type="button" className="text-[0.9rem] font-medium text-[var(--color-text-primary)] hover:underline" onClick={() => setSelectedId(p.id === selectedId ? null : p.id)}>
                      {p.name}
                    </button>
                    <div className="flex items-center gap-3 text-[0.72rem] text-[var(--color-text-muted)]">
                      {p.team_id ? <span title={tr("Shared with team {0}", [p.team_id])}>
        {rich("team: {0}", p.team_id)}
      </span> : <span>{tr("personal")}</span>}
                      <button type="button" className="hover:text-[var(--color-text-primary)]" onClick={() => onStartChat(p.id)}>
                        {tr("Start chat")}
                      </button>
                      {p.owner_email === userEmail ? (
                        <>
                          <button type="button" className="hover:text-[var(--color-text-primary)]" onClick={() => (onEditProject ? onEditProject(p.id) : openEditor(p))}>
                            {tr("Edit")}
                          </button>
                          <button type="button" className="hover:text-[var(--color-danger)]" onClick={() => setConfirmDeleteId(p.id)}>
                            {tr("Delete")}
                          </button>
                        </>
                      ) : null}
                    </div>
                  </div>
                  {p.instructions ? (
                    <p className="mt-1 whitespace-pre-wrap text-[0.78rem] leading-[1.5] text-[var(--color-text-secondary)]">{p.instructions}</p>
                  ) : null}
                  {p.id === selectedId ? (
                    <div className="mt-3 border-t border-[var(--color-border)] pt-2">
                      <p className="mb-1 text-[0.72rem] font-medium text-[var(--color-text-muted)]">
        {rich("Team learnings {0}", isOwner || selected?.team_id ? tr("(visible to all members)") : "")}
      </p>
                      {memories === undefined ? (
                        <p className="text-[0.75rem] text-[var(--color-text-muted)]">{tr("Loading…")}</p>
                      ) : memories.length === 0 ? (
                        <p className="text-[0.75rem] text-[var(--color-text-muted)]">
                          {tr("No team learnings yet. Save one from any chat in this project.")}
                        </p>
                      ) : (
                        <ul className="grid gap-1">
                          {memories.map((m) => (
                            <li key={m.id} className="flex items-start justify-between gap-2 text-[0.78rem] text-[var(--color-text-secondary)]">
                              <span>
                                {m.content}
                                {m.user_email ? <span className="ml-1 text-[0.68rem] text-[var(--color-text-muted)]">— {m.user_email}</span> : null}
                              </span>
                              <button type="button" className="text-[0.7rem] text-[var(--color-text-muted)] hover:text-[var(--color-danger)]" onClick={() => void deleteMemory(m.id)}>
                                {tr("Remove")}
                              </button>
                            </li>
                          ))}
                        </ul>
                      )}
                      <div className="mt-2 flex items-center gap-2">
                        <input
                          className="min-w-0 flex-1 rounded-[0.7rem] border border-[var(--color-border-strong)] bg-transparent px-2 py-1 text-[0.78rem] text-[var(--color-text-primary)] outline-none focus:border-[var(--color-accent)]"
                          placeholder={tr("Add a learning the whole project should know…")}
                          value={memoryDraft}
                          onChange={(e) => setMemoryDraft(e.target.value)}
                        />
                        <button type="button" className="rounded-[var(--radius-md)] border border-[var(--color-border-strong)] px-2.5 py-1 text-[0.72rem] text-[var(--color-text-secondary)] transition hover:bg-[var(--color-overlay-soft)] disabled:opacity-40 aria-disabled:opacity-40" {...addButton}>
                          {tr("Add")}
                        </button>
                      </div>
                    </div>
                  ) : null}
                </div>
              ))}
            </div>
          )}
        </div>
      </DialogShell>
      {confirmUnshare ? (
        <ConfirmDialog
          title={tr("Stop sharing this project with your team?")}
          confirmLabel={tr("Stop sharing")}
          confirmTone="danger"
          layer="stacked"
          busy={busy}
          onCancel={() => setConfirmUnshare(false)}
          onConfirm={() => {
            setConfirmUnshare(false);
            void save();
          }}
        >
          <p className="m-0">
            {tr("Every chat members shared into it stops being shared too.")}
          </p>
        </ConfirmDialog>
      ) : null}
      {confirmDeleteId ? (
        <ConfirmDialog
          title={tr("Delete {0}?", [projects.find((p) => p.id === confirmDeleteId)?.name ?? tr("this project")])}
          confirmLabel={tr("Delete project")}
          confirmTone="danger"
          layer="stacked"
          onCancel={() => setConfirmDeleteId(null)}
          onConfirm={() => {
            const id = confirmDeleteId;
            setConfirmDeleteId(null);
            void remove(id);
          }}
        >
          <p className="m-0">
            {tr("Its team learnings are lost, and every member’s chats leave the project and become temporary. Open the project to see the counts and export first.")}
          </p>
        </ConfirmDialog>
      ) : null}
    </>
  );
}
