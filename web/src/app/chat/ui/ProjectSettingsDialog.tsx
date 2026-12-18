import { rich } from "@/app/lib/i18n/rich";
import { formatNumber, t as tr, tCount } from "@/app/lib/i18n";
import { useEffect, useId, useRef, useState } from "react";
import { CloseButton } from "@/app/shared/ui/CloseButton";
import { DialogShell } from "@/app/shared/ui/DialogShell";
import { onRadioGroupKeyDown, radioTabIndex } from "@/app/shared/ui/radioGroupKeys";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { useChatToast } from "./ChatToasts";
import { LockGlyph } from "./ShareGlyphs";
import { ProjectVisibilityChoice } from "./NewProjectDialog";
import type { Project } from "./ProjectsModal";

// Project settings (B26–B31, decisions #48–#51). OWNER only: the gear on the
// project home and the rail project menu are the two ways in, and both are
// shown to the owner alone.
//
// One dialog, three panels below the shared fields:
//   • the footer (Delete project · Cancel · Save) — Save applies the name and
//     "Who can see it" together;
//   • Delete (B29) — inline, with real counts from /impact and Export first;
//   • Transfer (B30/B31) — a member picker inside settings. It happens right
//     away, separately from Save, and is unavailable until the project is
//     shared (only a team member can become the owner).
//
// Switching a shared project to Only you is not a visibility tweak: it
// unshares every shared chat and moves teammates' chats out to their unfiled
// chats. The line under the choice says so with real counts BEFORE Save (B28)
// rather than in a second confirm afterwards.

// GET /api/projects/{id}/impact (internal/store/team_sharing.go ProjectImpact).
export type ProjectImpact = {
  memories: number;
  chats: number;
  members: number;
  team_shared_chats: number;
  // Chats in this project owned by somebody OTHER than the owner: what making
  // the project personal unfiles. OPTIONAL and nullable on purpose — the
  // store's LeaveTeamImpact sets the precedent (internal/store/team_sharing.go):
  // "we could not work out what this costs you" must not render as "nothing".
  chats_from_teammates?: number | null;
  teammates_with_chats?: number | null;
};

// The B28 line: what making a shared project personal costs, in one sentence.
// null impact = we couldn't count, and the sentence says so instead of "0".
export function makePrivateImpactText(impact: ProjectImpact | null): string {
  if (!impact)
    return tr("Shared chats will become Only you, and chats from teammates will move to their unfiled chats, where they can expire. We couldn’t count them.");
  // Each clause is written whole for its count, so its verb, participle and
  // pronoun agree with it in Spanish and Portuguese ("1 chat compartido
  // pasará", "2 chats compartidos pasarán"), which English's "will become"
  // does not show. A second count in a clause (the teammates the chats come
  // from) is a counted noun of its own, which agrees on its own.
  const parts: string[] = [];
  const shared = impact.team_shared_chats;
  if (shared > 0)
    parts.push(
      tCount(shared, "1 shared chat will become Only you", "{0} shared chats will become Only you", [formatNumber(shared)]),
    );
  const mates = impact.chats_from_teammates;
  const people = impact.teammates_with_chats;
  if (typeof mates === "number" && mates > 0) {
    // Each count picks its own words: the chats' count the verb and pronoun
    // ("se moverá" / "se moverán"), the teammates' count its noun. One chat
    // comes from one teammate.
    const known = typeof people === "number" && people > 0;
    parts.push(
      // Two counts: the chats' count chooses here, the teammates' by tCount.
      mates === 1
        ? tr("1 chat from 1 teammate will move to their unfiled chats, where it can expire")
        : !known
          // never-one: one chat reads "1 chat from 1 teammate" above.
          ? tr("{0} chats from teammates will move to their unfiled chats, where they can expire", [formatNumber(mates)])
          // never-one: {0} is the chats' count; one chat reads "1 chat from 1 teammate" above.
          : tCount(
            people,
            "{0} chats from 1 teammate will move to their unfiled chats, where they can expire",
            "{0} chats from {1} teammates will move to their unfiled chats, where they can expire",
            [formatNumber(mates), formatNumber(people)],
          ),
    );
  } else if (typeof mates !== "number")
    // An older server, or a count it could not work out: say so rather than
    // letting a missing field read as "no teammates' chats move".
    parts.push(
      tr("chats from teammates will move to their unfiled chats, where they can expire (we couldn’t count those)"),
    );
  if (parts.length === 0)
    return tr("Only you will see this project. No chats are shared in it, so nothing else changes.");
  // At most two clauses (one per count above), each with its own subject:
  // one message a translation words itself, keeping the comma Spanish and
  // Portuguese put before "y" and "e" between such clauses (a list's last
  // item takes none).
  const text = parts.length > 1 ? tr("{0}, and {1}.", parts) : `${parts[0]}.`;
  return `${text[0].toUpperCase()}${text.slice(1)}`;
}

// The B29 list's first line.
export function deleteChatsText(impact: ProjectImpact | null): string {
  if (!impact || !Number.isFinite(impact.chats) || !Number.isFinite(impact.members))
    return tr("Every chat in it leaves the project and becomes temporary. They expire unless someone pins them.");
  if (impact.chats === 0) return tr("No chats are filed in it, so none become temporary.");
  // The chats' count picks the verbs and pronouns ("sale", "salen"), the
  // people's count its noun ("1 persona", "3 personas").
  const people = Math.max(impact.members, 1);
  if (impact.chats === 1) {
    return tCount(
      people,
      "1 chat from 1 person leaves the project and becomes temporary. It expires unless someone pins it.",
      "1 chat from {1} people leaves the project and becomes temporary. It expires unless someone pins it.",
      [impact.chats, formatNumber(people)],
    );
  }
  // never-one: {0} is the chats' count; one chat returns above.
  return tCount(
    people,
    "{0} chats from 1 person leave the project and become temporary. They expire unless someone pins them.",
    "{0} chats from {1} people leave the project and become temporary. They expire unless someone pins them.",
    [formatNumber(impact.chats), formatNumber(people)],
  );
}

// The /impact read both delete confirms (settings panel, rail kebab) and the
// B28 line share. settled=false until it lands; impact=null = couldn't count.
// Every new enabled read starts unsettled again: a count from an earlier
// opening (Only you → back → Only you) is stale, and a confirm gated on
// "settled" must wait for the fresh one rather than reuse it. The reset runs
// in the read's cleanup — whenever it is disabled or re-keyed — so the next
// enabled read begins from {settled:false} without a set-state in the body.
export function useImpact(projectId: string, enabled: boolean) {
  const [state, setState] = useState<{
    settled: boolean;
    impact: ProjectImpact | null;
  }>({ settled: false, impact: null });
  useEffect(() => {
    if (!enabled) return;
    let cancelled = false;
    void (async () => {
      try {
        const res = await fetch(
          `/api/projects/${encodeURIComponent(projectId)}/impact`,
          { cache: "no-store" },
        );
        const impact = res.ok ? ((await res.json()) as ProjectImpact) : null;
        if (!cancelled) setState({ settled: true, impact });
      } catch {
        if (!cancelled) setState({ settled: true, impact: null });
      }
    })();
    return () => {
      cancelled = true;
      setState({ settled: false, impact: null });
    };
  }, [projectId, enabled]);
  return state;
}

// Everyone who could own the project: its team plus the current owner
// (GET /projects/{id}/members, owner/admin only). null = not loaded.
function useMembers(projectId: string, enabled: boolean, nonce: number) {
  const [state, setState] = useState<{
    members: string[] | null;
    error: string | null;
  }>({ members: null, error: null });
  useEffect(() => {
    if (!enabled) return;
    let cancelled = false;
    void (async () => {
      try {
        const res = await fetch(
          `/api/projects/${encodeURIComponent(projectId)}/members`,
          { cache: "no-store" },
        );
        if (!res.ok) {
          if (!cancelled)
            setState({
              members: [],
              error: tr("Couldn’t load this project’s members (HTTP {0}).", [res.status]),
            });
          return;
        }
        const data = (await res.json()) as { members?: string[] };
        if (!cancelled) setState({ members: data.members ?? [], error: null });
      } catch {
        if (!cancelled)
          setState({
            members: [],
            error: tr("Couldn’t reach the server to list this project’s members."),
          });
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [projectId, enabled, nonce]);
  return state;
}

const pillPrimary =
  "rounded-[var(--radius-md)] bg-[var(--color-primary-fill)] px-4 py-1.5 text-[0.8125rem] font-semibold text-[var(--color-on-primary-fill)] transition enabled:hover:bg-[var(--color-primary-fill-hover)] focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)] disabled:opacity-50";
const pillDanger =
  "rounded-[var(--radius-md)] bg-[var(--color-danger)] px-4 py-1.5 text-[0.8125rem] font-semibold text-[var(--color-surface-1)] transition hover:opacity-90 focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)] disabled:opacity-50";

export function ProjectSettingsDialog({
  project,
  myTeam,
  isAdmin,
  onClose,
  onSave,
  onTransfer,
  onDelete,
}: {
  project: Project;
  // The viewer's team: "" = none, undefined = not read yet.
  myTeam: string | undefined;
  isAdmin?: boolean;
  onClose: () => void;
  // PATCH passthrough; resolves true on success (the parent toasts failures).
  onSave: (patch: { name?: string; team_shared?: boolean }) => Promise<boolean>;
  // Resolves null on success, or the server's reason.
  onTransfer: (toEmail: string) => Promise<string | null>;
  onDelete: () => void;
}) {
  const { notify } = useChatToast();
  const wasShared = Boolean(project.team_id);
  // The owner keeps the project after a transfer only through its team: an
  // owner who has left that team (the case transfer exists for) loses access,
  // and the server moves their chats in it back to temporary.
  const ownerStaysMember = !wasShared || myTeam === project.team_id;
  // The team this project is (or would be) shared with. A shared project
  // names its own team — the owner may since have moved (C-9).
  const team = wasShared ? project.team_id : myTeam;
  const [name, setName] = useState(project.name);
  const [shared, setShared] = useState(wasShared);
  const [panel, setPanel] = useState<null | "delete" | "transfer">(null);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [pick, setPick] = useState("");
  const [transferBusy, setTransferBusy] = useState(false);
  const [transferError, setTransferError] = useState<string | null>(null);
  const [membersNonce, setMembersNonce] = useState(0);
  const nameId = useId();
  const nameRef = useRef<HTMLInputElement | null>(null);

  const unsharing = wasShared && !shared;
  const impactState = useImpact(project.id, unsharing || panel === "delete");
  // Members: for the "<team> · N people" count and the transfer picker.
  // Only a shared project has a team roster to read.
  const membersState = useMembers(project.id, wasShared, membersNonce);
  const candidates = (membersState.members ?? []).filter(
    (m) => m.toLowerCase() !== project.owner_email.toLowerCase(),
  );
  const peopleCount =
    wasShared && membersState.members && !membersState.error
      ? membersState.members.length
      : undefined;
  const canTransfer = wasShared;

  const short = project.name;

  // Whether this dialog is still the one on screen. A save or transfer can
  // land after the person dismissed it (and maybe opened another project's
  // settings): closing then would close THAT dialog — onClose closes
  // whatever settings are open — and throw away its edits.
  const mounted = useRef(true);
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);
  const closeIfStillOpen = () => {
    if (mounted.current) onClose();
  };

  const save = async () => {
    if (saving) return;
    setError(null);
    const trimmed = name.trim();
    if (!trimmed) {
      setError(tr("A project needs a name."));
      return;
    }
    const patch: { name?: string; team_shared?: boolean } = {};
    if (trimmed !== project.name) patch.name = trimmed;
    if (shared !== wasShared) patch.team_shared = shared;
    if (Object.keys(patch).length === 0) {
      onClose();
      return;
    }
    setSaving(true);
    const ok = await onSave(patch);
    setSaving(false);
    if (!ok) return;
    closeIfStillOpen();
    if (shared && !wasShared)
      notify({ message: tr("Shared with {0}. Chats stay Only you.", [team || tr("your team")]) });
    else if (!shared && wasShared)
      notify({ message: tr("Project is Only you again.") });
    else notify({ message: tr("Project settings saved.") });
  };

  const transfer = async () => {
    if (!pick || transferBusy) return;
    setTransferBusy(true);
    setTransferError(null);
    const err = await onTransfer(pick);
    setTransferBusy(false);
    if (err) {
      setTransferError(err);
      return;
    }
    closeIfStillOpen();
    notify({ message: tr("{0} now owns {1}.", [pick, project.name]) });
  };

  let note: string;
  let noteTone: "default" | "warning" = "default";
  if (shared) {
    note = tr("{0} will see the instructions, Team learnings, and chats shared with them. Each chat stays Only you until its owner shares it.", [team || tr("Your team")]);
  } else if (unsharing) {
    noteTone = "warning";
    note = impactState.settled
      ? makePrivateImpactText(impactState.impact)
      : tr("Counting what changes…");
  } else {
    note = tr("Only you can see this project and its chats.");
  }

  return (
    <DialogShell
      label={tr("Settings for {0}", [project.name])}
      scrimLabel={tr("Close project settings")}
      onDismiss={onClose}
      initialFocusRef={nameRef}
      className="flex max-h-[90vh] max-w-[30rem] flex-col gap-4 overflow-y-auto p-5"
      testId="project-settings-dialog"
    >
      <div className="flex items-center justify-between gap-3">
        <h2 className="text-[1.05rem] font-semibold text-[var(--color-text-primary)]">
          {tr("Project settings")}
        </h2>
        <CloseButton label={tr("Close project settings")} onClick={onClose} />
      </div>

      <div className="grid gap-1.5">
        <Label
          htmlFor={nameId}
          className="text-[0.75rem] font-medium text-[var(--color-text-secondary)]"
        >
          {tr("Name")}
        </Label>
        <Input
          id={nameId}
          ref={nameRef}
          value={name}
          maxLength={128}
          // "Project name" stays the accessible name the e2e specs query by.
          aria-label={tr("Project name")}
          onChange={(e) => setName(e.target.value)}
        />
      </div>

      <ProjectVisibilityChoice
        // A shared project's team option is always available (it IS the
        // current state); otherwise it follows the viewer's own team.
        team={wasShared ? project.team_id : myTeam}
        teamShared={shared}
        peopleCount={peopleCount}
        isAdmin={isAdmin}
        note={note}
        noteTone={noteTone}
        onChange={setShared}
      />

      <div className="flex items-center gap-3 rounded-[var(--radius-md)] border border-[var(--color-border)] px-3 py-2.5 text-[0.8rem] leading-[1.45] text-[var(--color-text-secondary)]">
        <span className="flex min-w-0 flex-1 flex-col gap-0.5">
          <span>
            {rich("Owner: {0}. Only the owner can edit, share, or delete.", (
              <span className="text-[var(--color-text-primary)]">
                {project.owner_email}
              </span>
            ))}
          </span>
          {canTransfer ? null : (
            <span className="text-[var(--color-text-muted)]">
              {tr("Transfer needs a member, so share the project first.")}
            </span>
          )}
        </span>
        {canTransfer ? (
          <button
            type="button"
            aria-expanded={panel === "transfer"}
            className="shrink-0 rounded-[var(--radius-md)] border border-[var(--color-border-strong)] px-3 py-1 text-[0.78rem] font-medium text-[var(--color-text-primary)] transition hover:bg-[var(--color-overlay-soft)] focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)]"
            onClick={() => {
              setPanel(panel === "transfer" ? null : "transfer");
              setTransferError(null);
            }}
          >
            {tr("Transfer…")}
          </button>
        ) : (
          <button
            type="button"
            disabled
            aria-disabled="true"
            className="inline-flex shrink-0 cursor-not-allowed items-center gap-1 rounded-[var(--radius-md)] border border-dashed border-[var(--color-border-strong)] px-3 py-1 text-[0.78rem] font-medium text-[var(--color-text-disabled)]"
          >
            <LockGlyph className="size-3" />
            {tr("Transfer… (unavailable)")}
          </button>
        )}
      </div>

      {panel === "transfer" ? (
        <div
          role="group"
          aria-label={tr("Transfer ownership")}
          className="grid gap-2.5 rounded-[var(--radius-lg)] border border-[var(--color-border-strong)] bg-[var(--color-overlay-soft)] p-3"
        >
          <span className="text-[0.85rem] font-semibold text-[var(--color-text-primary)]">
            {tr("Transfer ownership")}
          </span>
          {membersState.members === null ? (
            <p className="m-0 text-[0.78rem] text-[var(--color-text-muted)]">
              {tr("Loading members…")}
            </p>
          ) : membersState.error ? (
            <p className="m-0 text-[0.78rem] leading-[1.5] text-[var(--color-danger)]">
              {membersState.error}{" "}
              <button
                type="button"
                className="underline"
                onClick={() => setMembersNonce((n) => n + 1)}
              >
                {tr("Try again")}
              </button>
            </p>
          ) : candidates.length === 0 ? (
            <p className="m-0 text-[0.78rem] leading-[1.5] text-[var(--color-text-secondary)]">
        {rich("Only a member can become the owner, and nobody else is on {0} yet.", team || tr("this project’s team"))}
      </p>
          ) : (
            <>
              <div role="radiogroup" aria-label={tr("New owner")} className="grid gap-1.5">
                {candidates.map((m, i) => (
                  <button
                    key={m}
                    type="button"
                    role="radio"
                    aria-checked={pick === m}
                    tabIndex={radioTabIndex(i, candidates.indexOf(pick))}
                    onKeyDown={onRadioGroupKeyDown}
                    onClick={() => setPick(m)}
                    className={[
                      "flex items-center gap-2.5 rounded-[var(--radius-md)] border px-2.5 py-2 text-left text-[0.82rem] text-[var(--color-text-primary)] transition focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)]",
                      pick === m
                        ? "border-[var(--color-accent)] bg-[color-mix(in_srgb,var(--color-accent)_12%,transparent)]"
                        : "border-[var(--color-border)] hover:bg-[var(--color-overlay-soft)]",
                    ].join(" ")}
                  >
                    <span
                      aria-hidden="true"
                      className="grid size-6 shrink-0 place-items-center rounded-full bg-[var(--color-overlay-strong)] text-[0.72rem] font-semibold uppercase text-[var(--color-text-secondary)]"
                    >
                      {m.charAt(0)}
                    </span>
                    <span className="min-w-0 flex-1 truncate">{m}</span>
                  </button>
                ))}
              </div>
              <p className="m-0 text-[0.78rem] leading-[1.5] text-[var(--color-text-secondary)]">
                {pick
                  ? ownerStaysMember
                    ? tr("{0} becomes the owner. You stay a member: you keep your chats here and can still share them, but you can’t edit settings, share the project, or delete it. This happens right away, separately from Save.", [pick])
                    : tr("{0} becomes the owner. You’re no longer on {1}, so you lose access to {2}, and your chats in it become temporary again. This happens right away, separately from Save.", [pick, project.team_id, short])
                  : tr("Pick who should own {0}.", [short])}
              </p>
            </>
          )}
          {transferError ? (
            <p role="alert" className="m-0 text-[0.78rem] text-[var(--color-danger)]">
              {transferError}
            </p>
          ) : null}
          <div className="flex justify-end gap-2">
            <Button
              type="button"
              variant="secondary"
              onClick={() => setPanel(null)}
            >
              {tr("Cancel")}</Button>
            {candidates.length > 0 ? (
              <Button
                type="button"
                variant="default"
                disabled={!pick || transferBusy}
                onClick={() => void transfer()}
              >
                {transferBusy ? tr("Transferring…") : tr("Transfer ownership")}
              </Button>
            ) : null}
          </div>
        </div>
      ) : null}

      {panel === "delete" ? (
        <div
          role="alertdialog"
          aria-label={tr("Delete {0}?", [short])}
          aria-describedby="project-settings-delete-body"
          className="grid gap-2.5 rounded-[var(--radius-lg)] border border-[var(--color-danger-border)] bg-[color-mix(in_srgb,var(--color-danger)_8%,transparent)] p-3"
        >
          <span className="text-[0.85rem] font-semibold text-[var(--color-text-primary)]">
        {rich("Delete {0}?", short)}
      </span>
          <ul id="project-settings-delete-body" className="m-0 grid list-disc gap-1 pl-[1.1rem] text-[0.8rem] leading-[1.5] text-[var(--color-text-secondary)]">
            <li>
              {impactState.settled
                ? deleteChatsText(impactState.impact)
                : tr("Counting the chats in it…")}
            </li>
            <li>
              {impactState.impact && Number.isFinite(impactState.impact.memories)
                ? tr("Team learnings ({0}) are lost.", [impactState.impact.memories])
                : tr("Its team learnings are lost.")}
            </li>
            <li>{tr("Instructions and sharing are removed.")}</li>
          </ul>
          <div className="flex flex-wrap items-center gap-2">
            <Button asChild variant="secondary">
              <a href={`/api/projects/${encodeURIComponent(project.id)}/export`}>
                {tr("Export first")}
              </a>
            </Button>
            <span className="flex-1" />
            <Button
              type="button"
              variant="secondary"
              onClick={() => setPanel(null)}
            >
              {tr("Cancel")}</Button>
            <Button
              type="button"
              variant="destructive"
              // The list above promises real counts; the delete waits until
              // they land (a failed count still settles, with honest wording).
              disabled={!impactState.settled}
              className={pillDanger}
              onClick={() => {
                if (!impactState.settled) return;
                onClose();
                onDelete();
              }}
            >
              {tr("Delete project")}
            </Button>
          </div>
        </div>
      ) : null}

      {error ? (
        <p role="alert" className="m-0 text-[0.78rem] text-[var(--color-danger)]">
          {error}
        </p>
      ) : null}

      {panel === null ? (
        <div className="flex items-center gap-2">
          <Button
            type="button"
            variant="ghost"
            size="sm"
            className="text-[var(--color-danger)] enabled:hover:bg-[color-mix(in_srgb,var(--color-danger)_10%,transparent)] enabled:hover:text-[var(--color-danger)]"
            onClick={() => setPanel("delete")}
          >
            {tr("Delete project")}
          </Button>
          <span className="flex-1" />
          <Button type="button" variant="secondary" onClick={onClose}>
            {tr("Cancel")}</Button>
          <Button
            type="button"
            variant="default"
            // Switching to Only you promises the counts BEFORE Save (B28), so
            // Save waits until they land; a failed count still settles, with
            // its honest "couldn't count" wording.
            disabled={saving || (unsharing && !impactState.settled)}
            className={pillPrimary}
            onClick={() => void save()}
          >
            {saving ? tr("Saving…") : tr("Save")}
          </Button>
        </div>
      ) : null}
    </DialogShell>
  );
}
