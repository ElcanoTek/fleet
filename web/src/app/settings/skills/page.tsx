import { skillDescription } from "@/app/lib/i18n/bundle";
import { t as tr } from "@/app/lib/i18n";
import { rich } from "@/app/lib/i18n/rich";
import { useEffect, useRef, useState } from "react";

import {
  btnClass,
  CodeChip,
  ConnBadge,
  InlineConfirmButton,
  RevealButton,
  SETTINGS_INPUT,
  FormActions,
  MissingFieldsHint,
  useFocusOnOpen,
} from "../ui/atoms";
import {
  ConnEmpty,
  ConnField,
  ConnPanel,
  ConnPanelHead,
  ConnPanelSub,
  ConnRows,
  CopyChip,
  DirSearch,
  SetSection,
} from "../ui/panels";
import { ClampText } from "../ui/atoms";
import { responseErrorText } from "@/app/lib/responseError";
import { errorMessage } from "@/app/shared/lib/errorMessage";
import { fetchMe } from "@/app/shared/lib/account";

// Skills library (Settings → Skills, fleet-unified settings pass). Two panels
// on the design's .skill-row anatomy: "Your skills" — the personal skill
// builder (docs/SKILLS.md phase 2: DB-owned, materialized only into the
// author's own runs, with the active/disabled/proposed lifecycle) — and the
// "Workspace pack" — every Agent Skill loaded on this deployment (the
// operator's bundle skills plus fleet's built-in pack), searchable with a full
// SKILL.md read view. Skills are invoked from chat by starting a message with
// "/<skill-name>" (the composer autocompletes them), or picked up
// automatically when a task matches a skill's description — every row leads
// with a copy chip so the invocation is one click away.

type SkillEntry = {
  name: string;
  description: string;
  source: string; // "bundle" | "plugin" | "builtin" | "workspace"
  plugin?: string; // the Agent Plugin name when source is "plugin"
  shared_by?: string; // author email when source is "workspace"
  // A workspace-shared skill an admin turned on for everyone: it already takes
  // part in the viewer's chats, so the row shows that instead of "Add to my
  // skills".
  enabled_for_all?: boolean;
  // The skill's declared `allowed-tools` (from SKILL.md frontmatter), surfaced
  // for review. fleet does NOT enforce it — a skill's real limits are the
  // sandbox, MCP allowlist, and approval gate — so it reads as a declared
  // contract, not a permission grant. Absent for skills that don't declare it.
  declared_allowed_tools?: string[];
};

type SkillDetail = SkillEntry & { content: string; body?: string };

// A skill the user authored in the builder (docs/SKILLS.md phase 2/3): DB-owned,
// private by default or shared with the workspace.
type UserSkill = {
  id: string;
  name: string;
  description: string;
  body: string;
  status: "active" | "disabled" | "proposed";
  visibility?: "private" | "workspace";
  // On for everyone (admins only): every user's chats load this skill from
  // this row, with no "Add to my skills" step.
  enabled_for_all?: boolean;
};

const EMPTY_DRAFT = {
  id: "",
  name: "",
  description: "",
  body: "",
  visibility: "private" as "private" | "workspace",
};

// skillMd composes the SKILL.md a personal skill materializes as (the same
// frontmatter + body shape /api/skills/{name} returns for pack skills), so
// "View" reads identically across both panels.
function skillMd(sk: { name: string; description: string; body: string }): string {
  return `---\nname: ${sk.name}\ndescription: ${sk.description}\n---\n\n${sk.body}`;
}

// The design's .skill-row anatomy, shared by both panels so personal and pack
// rows read identically (head chip line, description, expandable SKILL.md).
// grid-cols-[minmax(0,1fr)]: a bare grid's one column grows to its widest
// child, so the unwrapped button row made the whole row (description
// included) wider than its card on a phone.
const SKILL_ROW =
  "grid grid-cols-[minmax(0,1fr)] gap-[0.45rem] border-b border-[var(--color-border-subtle)] px-[0.1rem] py-3 last:border-b-0";
// The row's buttons: to the right while they fit beside the name, and onto
// further lines (still right-aligned) when they do not.
const SKILL_ACTIONS =
  "ml-auto inline-flex max-w-full flex-wrap justify-end gap-[0.35rem] max-sm:order-1 max-sm:ml-0 max-sm:mt-[0.1rem] max-sm:justify-start";
// What a row shows under its buttons on a phone (the opened SKILL.md, its
// loading line or error).
const SKILL_BELOW = "max-sm:order-2";
// From sm up the head is one line: name and badges on the left, buttons on
// the right. On a phone five buttons never fit beside the name, and wrapped
// under it, right-aligned, they left a ragged block between the name and
// what the skill does. So there the head dissolves (`contents`) and the row
// reads top to bottom: name and status, the description, then one row of
// buttons starting at the left edge, then the opened SKILL.md.
const SKILL_HEAD = "flex flex-wrap items-center gap-[0.55rem] max-sm:contents";
const SKILL_TITLE = "flex min-w-0 flex-wrap items-center gap-[0.55rem]";
// The design's .skill-desc metrics, applied over ClampText's base (with
// per-utility importance — same-property utilities are order-fragile). The
// brief adds the 3-line clamp + expand the mock lacks.
const SKILL_DESC = "text-[0.76rem]! leading-[1.55]!";
// .code-block.skill-md — capped height so a long SKILL.md scrolls inside the
// row instead of stretching the page.
const SKILL_MD =
  "max-sm:order-2 mt-[0.15rem] max-h-[23rem] overflow-y-auto whitespace-pre-wrap [overflow-wrap:anywhere] rounded-[var(--radius-md)] border border-[var(--color-border)] bg-[var(--color-overlay-soft)] px-[0.95rem] py-[0.8rem] font-[family-name:var(--font-code)] text-[0.74rem] leading-[1.75] text-[var(--color-text-secondary)]";

const LOADING = "m-0 py-3 text-center text-[0.79rem] text-[var(--color-text-muted)]";

export default function SkillsPage() {
  const [skills, setSkills] = useState<SkillEntry[] | null>(null);
  const [query, setQuery] = useState("");
  const [openSkill, setOpenSkill] = useState<string | null>(null);
  const [detail, setDetail] = useState<SkillDetail | null>(null);
  // Monotonic ticket for view(): each click takes a new number and a response
  // only lands if its ticket is still current, so clicking A then B can never
  // paint A's body under B's header when A's fetch finishes last.
  const viewSeq = useRef(0);
  const [error, setError] = useState<string | null>(null);
  // Which pack skill's SKILL.md read failed, and why — rendered in that row
  // where "Loading…" would otherwise spin forever. Keyed by name so a failure
  // for a skill that has since been closed (or superseded) renders nowhere.
  const [viewError, setViewError] = useState<{ name: string; message: string } | null>(null);
  const [mine, setMine] = useState<UserSkill[] | null>(null);
  // Why the personal-skills read failed (null = it didn't). The panel used to
  // swallow the failure and stay on "Loading…" for good.
  const [mineError, setMineError] = useState<string | null>(null);
  // Which personal skill is expanded (by id — a personal skill may share a
  // name with a pack skill, so the two panels track expansion independently).
  const [openMine, setOpenMine] = useState<string | null>(null);
  // The builder form: id === "" is a new skill; otherwise an edit.
  const [draft, setDraft] = useState<typeof EMPTY_DRAFT | null>(null);
  const firstFieldRef = useFocusOnOpen<HTMLInputElement>(draft !== null, draft?.id ?? null);
  const [busy, setBusy] = useState(false);
  const editorRef = useRef<HTMLDivElement | null>(null);
  // Whether to offer "Turn on for everyone". Presentation only: the server
  // refuses the write from anyone who is not an admin, and a failed account
  // read simply leaves the button out.
  const [isAdmin, setIsAdmin] = useState(false);
  useEffect(() => {
    let stale = false;
    void fetchMe().then((me) => {
      if (!stale) setIsAdmin(me?.admin === true);
    });
    return () => {
      stale = true;
    };
  }, []);

  useEffect(() => {
    let stale = false;
    fetch("/api/skills", { cache: "no-store" })
      .then(async (res) => {
        if (!res.ok) throw new Error(tr("Failed to load skills: {0}", [res.status]));
        return (await res.json()) as { skills: SkillEntry[]; shared_skills?: SkillEntry[] };
      })
      .then((data) => {
        if (!stale) setSkills([...(data.skills ?? []), ...(data.shared_skills ?? [])]);
      })
      .catch((e: unknown) => {
        if (!stale) setError(errorMessage(e, tr("Failed to load skills.")));
      });
    fetch("/api/user-skills", { cache: "no-store" })
      .then(async (res) => {
        if (!res.ok) throw new Error(tr("Failed to load your skills: {0}", [res.status]));
        return (await res.json()) as { skills: UserSkill[] };
      })
      .then((data) => {
        if (stale) return;
        setMine(data.skills ?? []);
        setMineError(null);
      })
      .catch((e: unknown) => {
        if (stale) return;
        // An empty list under an error line: the rows are unknown, not absent,
        // and the panel must leave "Loading…" so Retry has somewhere to live.
        setMine([]);
        setMineError(errorMessage(e, tr("Failed to load your skills.")));
      });
    return () => {
      stale = true;
    };
  }, []);

  const reloadWorkspacePack = () =>
    fetch("/api/skills", { cache: "no-store" })
      .then(async (res) => {
        if (!res.ok) throw new Error(tr("Failed to load skills: {0}", [res.status]));
        return (await res.json()) as { skills: SkillEntry[]; shared_skills?: SkillEntry[] };
      })
      .then((data) => {
        setSkills([...(data.skills ?? []), ...(data.shared_skills ?? [])]);
      })
      .catch(() => {
        // Keep current pack list on refresh error.
      });

  const reloadMine = () =>
    fetch("/api/user-skills", { cache: "no-store" })
      .then(async (res) => {
        if (!res.ok) throw new Error(tr("Failed to load your skills: {0}", [res.status]));
        return (await res.json()) as { skills: UserSkill[] };
      })
      .then((data) => {
        setMine(data.skills ?? []);
        setMineError(null);
      })
      .catch((e: unknown) => {
        setMine((prev) => prev ?? []);
        setMineError(errorMessage(e, tr("Failed to load your skills.")));
      });

  const saveDraft = () => {
    if (!draft) return;
    setBusy(true);
    setError(null);
    const isNew = draft.id === "";
    fetch(isNew ? "/api/user-skills" : `/api/user-skills/${encodeURIComponent(draft.id)}`, {
      method: isNew ? "POST" : "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        name: draft.name.trim(),
        description: draft.description.trim(),
        body: draft.body,
        visibility: draft.visibility,
        // An edit must not change the lifecycle state — resend the current one.
        ...(isNew ? {} : { status: mine?.find((m) => m.id === draft.id)?.status ?? "active" }),
      }),
    })
      .then(async (res) => {
        if (!res.ok) throw new Error(await responseErrorText(res, tr("Save failed")));
        setDraft(null);
        await reloadMine();
        await reloadWorkspacePack();
      })
      .catch((e: unknown) => setError(errorMessage(e, tr("Save failed."))))
      .finally(() => setBusy(false));
  };

  const toggleShareMine = (sk: UserSkill) => {
    setBusy(true);
    setError(null);
    const nextVisibility = sk.visibility === "workspace" ? "private" : "workspace";
    fetch(`/api/user-skills/${encodeURIComponent(sk.id)}`, {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        name: sk.name,
        description: sk.description,
        body: sk.body,
        status: nextVisibility === "workspace" ? "active" : sk.status === "proposed" ? "active" : sk.status,
        visibility: nextVisibility,
      }),
    })
      .then(async (res) => {
        if (!res.ok) throw new Error(await responseErrorText(res, tr("Share update failed")));
        await reloadMine();
        await reloadWorkspacePack();
      })
      .catch((e: unknown) => setError(errorMessage(e, tr("Share update failed."))))
      .finally(() => setBusy(false));
  };

  // toggleForAllMine switches a workspace-shared skill on (or off) for
  // everyone. The rest of the skill is sent back unchanged, since the route
  // replaces the whole row.
  const toggleForAllMine = (sk: UserSkill) => {
    setBusy(true);
    setError(null);
    fetch(`/api/user-skills/${encodeURIComponent(sk.id)}`, {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        name: sk.name,
        description: sk.description,
        body: sk.body,
        status: sk.status,
        enabled_for_all: !sk.enabled_for_all,
      }),
    })
      .then(async (res) => {
        if (!res.ok) throw new Error(await responseErrorText(res, tr("Update failed")));
        await reloadMine();
        await reloadWorkspacePack();
      })
      .catch((e: unknown) => setError(errorMessage(e, tr("Update failed."))))
      .finally(() => setBusy(false));
  };

  const toggleMine = (sk: UserSkill) => {
    setBusy(true);
    setError(null);
    fetch(`/api/user-skills/${encodeURIComponent(sk.id)}`, {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        name: sk.name,
        description: sk.description,
        body: sk.body,
        status: sk.status === "active" ? "disabled" : "active",
        visibility: sk.visibility ?? "private",
      }),
    })
      .then(async (res) => {
        if (!res.ok) throw new Error(await responseErrorText(res, tr("Update failed")));
        await reloadMine();
        await reloadWorkspacePack();
      })
      .catch((e: unknown) => setError(errorMessage(e, tr("Update failed."))))
      .finally(() => setBusy(false));
  };

  // approveMine flips an agent-proposed skill to active. If the proposal was
  // staged as "<base>-proposed" over an existing skill named "<base>", the
  // server atomically merges the proposed revision into "<base>" and removes
  // the staging row in one transaction.
  const approveMine = (sk: UserSkill, shareWithWorkspace = false) => {
    setBusy(true);
    setError(null);
    const baseName = sk.name.endsWith("-proposed") ? sk.name.slice(0, -"-proposed".length) : "";
    const baseSkill = baseName ? mine?.find((m) => m.name === baseName && m.id !== sk.id) : undefined;
    const targetName = baseSkill ? baseSkill.name : sk.name.length > 64 && baseName ? baseName : sk.name;
    const targetVisibility = shareWithWorkspace
      ? "workspace"
      : (baseSkill?.visibility ?? sk.visibility ?? "private");
    fetch(`/api/user-skills/${encodeURIComponent(sk.id)}`, {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        name: targetName,
        description: sk.description,
        body: sk.body,
        status: "active",
        visibility: targetVisibility,
      }),
    })
      .then(async (res) => {
        if (!res.ok) throw new Error(await responseErrorText(res, tr("Approve failed")));
        await reloadMine();
        await reloadWorkspacePack();
      })
      .catch((e: unknown) => setError(errorMessage(e, tr("Approve failed."))))
      .finally(() => setBusy(false));
  };

  // Deletion confirms inline (the two-click InlineConfirmButton) instead of a
  // native window.confirm dialog — the destructive intent stays in the row.
  const deleteMine = (sk: UserSkill) => {
    setBusy(true);
    setError(null);
    fetch(`/api/user-skills/${encodeURIComponent(sk.id)}`, { method: "DELETE" })
      .then(async (res) => {
        if (!res.ok && res.status !== 204) {
          throw new Error(await responseErrorText(res, tr("Delete failed")));
        }
        await reloadMine();
        await reloadWorkspacePack();
      })
      .catch((e: unknown) => setError(errorMessage(e, tr("Delete failed."))))
      .finally(() => setBusy(false));
  };

  const addSharedToMine = (s: SkillEntry) => {
    setBusy(true);
    setError(null);
    fetch(`/api/skills/${encodeURIComponent(s.name)}`, { cache: "no-store" })
      .then(async (res) => {
        if (!res.ok) throw new Error(await responseErrorText(res, tr("Failed to load skill")));
        return (await res.json()) as SkillDetail;
      })
      .then(async (d) => {
        const body = (d.body ?? d.content.replace(/^---[\s\S]*?---\s*/, "")).trim();
        const res = await fetch("/api/user-skills", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({
            name: d.name || s.name,
            description: d.description || s.description,
            body,
            visibility: "private",
          }),
        });
        if (!res.ok) throw new Error(await responseErrorText(res, tr("Failed to add skill")));
        await reloadMine();
      })
      .catch((e: unknown) => setError(errorMessage(e, tr("Failed to add skill."))))
      .finally(() => setBusy(false));
  };

  // cloneToDraft opens a Workspace pack skill (bundle, shared workspace, plugin,
  // or built-in) in the "Your skills" editor so any user can customize it and
  // optionally share their updated version with the workspace in one click.
  const cloneToDraft = (s: SkillEntry) => {
    setBusy(true);
    setError(null);
    fetch(`/api/skills/${encodeURIComponent(s.name)}`, { cache: "no-store" })
      .then(async (res) => {
        if (!res.ok) throw new Error(await responseErrorText(res, tr("Failed to load skill")));
        return (await res.json()) as SkillDetail;
      })
      .then((d) => {
        const existing = mine?.find((m) => m.name === (d.name || s.name));
        const body = (d.body ?? d.content.replace(/^---[\s\S]*?---\s*/, "")).trim();
        // Loading another skill into a form that is already open may leave
        // the form's id unchanged (two copies are both new): move the cursor.
        firstFieldRef.current?.focus();
        setDraft({
          id: existing?.id ?? "",
          name: d.name || s.name,
          description: d.description || s.description,
          body,
          visibility: existing
            ? existing.visibility === "workspace"
              ? "workspace"
              : "private"
            : s.source === "bundle" || s.source === "workspace"
              ? "workspace"
              : "private",
        });
        setTimeout(() => {
          editorRef.current?.scrollIntoView?.({ behavior: "smooth", block: "nearest" });
        }, 0);
      })
      .catch((e: unknown) => setError(errorMessage(e, tr("Failed to load skill."))))
      .finally(() => setBusy(false));
  };

  // loadDetail fetches one pack skill's SKILL.md into the open row. Split from
  // view() so the row's Retry can re-run the fetch without re-toggling.
  const loadDetail = (name: string) => {
    const seq = ++viewSeq.current;
    setViewError(null);
    setDetail(null);
    fetch(`/api/skills/${encodeURIComponent(name)}`, { cache: "no-store" })
      .then(async (res) => {
        if (!res.ok) throw new Error(tr("Failed to load skill: {0}", [res.status]));
        return (await res.json()) as SkillDetail;
      })
      .then((d) => {
        if (seq === viewSeq.current) setDetail(d);
      })
      .catch((e: unknown) => {
        // A superseded request's failure is about a skill no longer open.
        if (seq !== viewSeq.current) return;
        setViewError({ name, message: errorMessage(e, tr("Failed to load skill.")) });
      });
  };

  const view = (name: string) => {
    if (openSkill === name) {
      viewSeq.current++; // retire the open row's in-flight read
      setOpenSkill(null);
      setDetail(null);
      setViewError(null);
      return;
    }
    setOpenSkill(name);
    loadDetail(name);
  };

  const q = query.trim().toLowerCase();
  // Every field is lowercased against the lowercased query: a skill named
  // "PDF-Extract" or sourced "Bundle" used to be unfindable by "pdf".
  const filtered = (skills ?? []).filter(
    (s) =>
      !q ||
      s.name.toLowerCase().includes(q) ||
      s.description.toLowerCase().includes(q) ||
      s.source.toLowerCase().includes(q),
  );

  return (
    <SetSection
      title={tr("Skills")}
      intro={
        <>
          {rich("Skills are saved instructions for jobs you repeat. The assistant uses one when it fits the request, or you can ask for one by starting a message with {0}. Click a name below to copy it.", <CodeChip>/skill-name</CodeChip>)}
        </>
      }
    >
      {error ? <p className="mb-4 text-[0.78rem] text-[var(--color-danger)]">{error}</p> : null}

      <ConnPanel>
        <ConnPanelHead title={tr("Your skills")}>
          <RevealButton
            open={draft !== null}
            closedLabel={tr("New skill")}
            disabled={busy}
            onClick={() => setDraft(draft ? null : { ...EMPTY_DRAFT })}
          />
        </ConnPanelHead>
        <ConnPanelSub>
          {tr("Skills you write work in your chats. Keep one private or share it with your workspace.")}
        </ConnPanelSub>

        {draft ? (
          // .skill-create — the builder form doubles as the editor (draft.id
          // distinguishes); a bottom rule separates it from the rows below.
          <div
            ref={editorRef}
            className="mb-3 grid gap-[0.75rem] border-b border-[var(--color-border-subtle)] pb-4"
          >
            <ConnField label={tr("Name (lowercase-kebab, e.g. deal-check)")}>
              <input
                id="skillName"
                ref={firstFieldRef}
                className={SETTINGS_INPUT}
                placeholder="my-skill"
                // An example of a skill's name: an identifier.
                translate="no"
                value={draft.name}
                onChange={(e) => setDraft({ ...draft, name: e.target.value })}
              />
            </ConnField>
            <ConnField label={tr("Description — one line: what it does and when to use it (this is how the agent decides the skill applies)")}>
              <input
                id="skillDescription"
                className={SETTINGS_INPUT}
                placeholder={tr("Verify a deal sheet before it goes to a client — use when asked to review or send a deal sheet.")}
                value={draft.description}
                onChange={(e) => setDraft({ ...draft, description: e.target.value })}
              />
            </ConnField>
            <ConnField label={tr("Instructions (markdown — concrete steps the agent follows)")}>
              <textarea
                id="skillBody"
                className={`${SETTINGS_INPUT} min-h-[9rem]! resize-y pt-[0.55rem]! font-[family-name:var(--font-code)] text-[0.76rem]! leading-[1.6]`}
                placeholder={tr("1. Read the attached sheet.\n2. Check…")}
                value={draft.body}
                onChange={(e) => setDraft({ ...draft, body: e.target.value })}
              />
            </ConnField>
            <label className="flex cursor-pointer items-center gap-2 text-[0.78rem] text-[var(--color-text-secondary)]">
              <input
                type="checkbox"
                checked={draft.visibility === "workspace"}
                onChange={(e) =>
                  setDraft({ ...draft, visibility: e.target.checked ? "workspace" : "private" })
                }
              />
              <span>
                {rich("Share with your workspace so teammates can see {0} and add it to their own skills", <CodeChip>/{draft.name || "name"}</CodeChip>)}
              </span>
            </label>
            {/* The design tightens .conn-form-actions' top margin inside
                .skill-create (the grid gap already provides the spacing). */}
            <FormActions
              className="mt-[0.1rem]"
              hint={<MissingFieldsHint id="skillMissing" missing={draft.name.trim() ? [] : [tr("Name")]} />}
            >
              <button
                type="button"
                className={btnClass({ sm: true, reveal: true })}
                disabled={busy}
                onClick={() => setDraft(null)}
              >
                {tr("Cancel")}</button>
              <button
                type="button"
                className={btnClass({ variant: "primary" })}
                disabled={busy || !draft.name.trim()}
                aria-describedby={draft.name.trim() ? undefined : "skillMissing"}
                onClick={saveDraft}
              >
                {draft.id === "" ? tr("Create skill") : tr("Save changes")}
              </button>
            </FormActions>
          </div>
        ) : null}

        {mineError ? (
          <p
            role="alert"
            data-testid="skills-mine-error"
            className="mb-3 flex flex-wrap items-center justify-between gap-2 text-[0.78rem] text-[var(--color-danger)]"
          >
            <span>{mineError}</span>
            <button
              type="button"
              className={btnClass({ sm: true, reveal: true })}
              disabled={busy}
              onClick={() => void reloadMine()}
            >
              {tr("Retry")}
            </button>
          </p>
        ) : null}
        {mine === null ? (
          <p className={LOADING}>{tr("Loading…")}</p>
        ) : mine.length === 0 && mineError ? null : mine.length === 0 && !draft ? (
          <ConnEmpty>
            {tr("No skills yet. Write down a job you repeat and the assistant will use it when it fits.")}
          </ConnEmpty>
        ) : (
          <ConnRows>
            {mine.map((sk) => (
              <div key={sk.id} data-testid={`skill-row-${sk.name}`} className={SKILL_ROW}>
                <div className={SKILL_HEAD}>
                  <span className={SKILL_TITLE}>
                    <CopyChip name={sk.name} />
                    <ConnBadge
                      variant={
                        sk.status === "active"
                          ? "success"
                          : sk.status === "proposed"
                            ? "warn"
                            : "neutral"
                      }
                    >
                      {sk.status === "active"
                        ? tr("Active\u0004skill")
                        : sk.status === "proposed"
                          ? tr("Proposed by agent")
                          : tr("Disabled\u0004skill")}
                    </ConnBadge>
                    {sk.visibility === "workspace" ? (
                      <ConnBadge variant="neutral">
                        {sk.status === "active" ? tr("Shared with workspace") : tr("Shared (when enabled)")}
                      </ConnBadge>
                    ) : null}
                    {sk.visibility === "workspace" && sk.enabled_for_all ? (
                      <ConnBadge variant="success">
                        {sk.status === "active" ? tr("On for everyone") : tr("On for everyone (when enabled)")}
                      </ConnBadge>
                    ) : null}
                  </span>
                  <span className={SKILL_ACTIONS}>
                    {sk.status === "proposed" ? (
                      <>
                        <button
                          type="button"
                          className={btnClass({ sm: true, reveal: true })}
                          disabled={busy}
                          onClick={() => approveMine(sk)}
                        >
                          {tr("Approve")}
                        </button>
                        <button
                          type="button"
                          className={btnClass({ sm: true, reveal: true })}
                          disabled={busy}
                          onClick={() => approveMine(sk, true)}
                        >
                          {tr("Approve & share")}
                        </button>
                      </>
                    ) : (
                      <button
                        type="button"
                        className={btnClass({ sm: true, reveal: true })}
                        disabled={busy}
                        aria-label={sk.visibility === "workspace" ? undefined : tr("Share with workspace")}
                        onClick={() => toggleShareMine(sk)}
                      >
                        {sk.visibility === "workspace" ? (
                          tr("Unshare")
                        ) : (
                          // "Share" on a phone, so the row's buttons fit one
                          // line; the button keeps its full name for screen
                          // readers (aria-label above).
                          <>
                            <span className="sm:hidden">{tr("Share")}</span>
                            <span className="max-sm:hidden">{tr("Share with workspace")}</span>
                          </>
                        )}
                      </button>
                    )}
                    {sk.visibility === "workspace" &&
                    sk.status === "active" &&
                    (isAdmin || sk.enabled_for_all) ? (
                      <button
                        type="button"
                        className={btnClass({ sm: true, reveal: true })}
                        disabled={busy}
                        onClick={() => toggleForAllMine(sk)}
                      >
                        {sk.enabled_for_all ? tr("Turn off for everyone") : tr("Turn on for everyone")}
                      </button>
                    ) : null}
                    <button
                      type="button"
                      className={btnClass({ sm: true, reveal: true })}
                      disabled={busy}
                      onClick={() =>
                        setDraft({
                          id: sk.id,
                          name: sk.name,
                          description: sk.description,
                          body: sk.body,
                          visibility: sk.visibility === "workspace" ? "workspace" : "private",
                        })
                      }
                    >
                      {tr("Edit")}
                    </button>
                    {sk.status !== "proposed" ? (
                      <button
                        type="button"
                        className={btnClass({ sm: true, reveal: true })}
                        disabled={busy}
                        onClick={() => toggleMine(sk)}
                      >
                        {sk.status === "active" ? tr("Disable") : tr("Enable")}
                      </button>
                    ) : null}
                    <button
                      type="button"
                      className={btnClass({ sm: true, reveal: true })}
                      aria-expanded={openMine === sk.id}
                      onClick={() => setOpenMine(openMine === sk.id ? null : sk.id)}
                    >
                      {openMine === sk.id ? tr("Hide") : tr("View")}
                    </button>
                    <InlineConfirmButton
                      label={tr("Delete")}
                      onConfirm={() => deleteMine(sk)}
                      disabled={busy}
                    />
                  </span>
                </div>
                {sk.description ? <ClampText text={sk.description} className={SKILL_DESC} /> : null}
                {openMine === sk.id ? <pre className={SKILL_MD}>{skillMd(sk)}</pre> : null}
              </div>
            ))}
          </ConnRows>
        )}
      </ConnPanel>

      <ConnPanel>
        <ConnPanelHead title={tr("Workspace skills")} />
        <ConnPanelSub>
          {tr("Available to everyone in your workspace, including the skills that come with Fleet.")}
        </ConnPanelSub>
        <DirSearch
          className="mb-[0.35rem]"
          value={query}
          onChange={setQuery}
          placeholder={skills?.length === 1 ? tr("Search 1 skill…") : tr("Search {0} skills…", [skills?.length ?? 0])}
          label={tr("Search workspace skills")}
        />
        {skills === null ? (
          <p className={LOADING}>{tr("Loading…")}</p>
        ) : filtered.length === 0 ? (
          q ? (
            <ConnEmpty>{tr("No skills match “{0}”.", [query])}</ConnEmpty>
          ) : (
            <ConnEmpty>{tr("No skills are installed on this deployment.")}</ConnEmpty>
          )
        ) : (
          <ConnRows>
            {filtered.map((s) => (
              <div key={s.name} data-testid={`skill-row-${s.name}`} className={SKILL_ROW}>
                <div className={SKILL_HEAD}>
                  <span className={SKILL_TITLE}>
                    <CopyChip name={s.name} />
                    <ConnBadge
                      variant={
                        s.source === "bundle" || s.source === "workspace" ? "success" : "neutral"
                      }
                    >
                      {s.source === "bundle"
                        ? tr("Workspace")
                        : s.source === "workspace"
                          ? tr("Shared{0}", [s.shared_by ? `: ${s.shared_by}` : ""])
                          : s.source === "plugin"
                            ? tr("Plugin{0}", [s.plugin ? `: ${s.plugin}` : ""])
                            : tr("Built-in")}
                    </ConnBadge>
                    {s.source === "workspace" && s.enabled_for_all ? (
                      <ConnBadge variant="success">{tr("On for everyone")}</ConnBadge>
                    ) : null}
                  </span>
                  <span className={SKILL_ACTIONS}>
                    {s.source === "workspace" &&
                    !s.enabled_for_all &&
                    !mine?.some((m) => m.name === s.name) ? (
                      <button
                        type="button"
                        className={btnClass({ sm: true, reveal: true })}
                        disabled={busy}
                        onClick={() => addSharedToMine(s)}
                      >
                        {tr("Add to my skills")}
                      </button>
                    ) : null}
                    <button
                      type="button"
                      className={btnClass({ sm: true, reveal: true })}
                      disabled={busy}
                      onClick={() => cloneToDraft(s)}
                    >
                      {tr("Clone & edit")}
                    </button>
                    <button
                      type="button"
                      className={`flex-none ${btnClass({ sm: true, reveal: true })}`}
                      aria-expanded={openSkill === s.name}
                      onClick={() => view(s.name)}
                    >
                      {openSkill === s.name ? tr("Hide") : tr("View")}
                    </button>
                  </span>
                </div>
                <ClampText text={skillDescription(s)} className={SKILL_DESC} />
                {s.declared_allowed_tools && s.declared_allowed_tools.length > 0 ? (
                  <p className="mb-0 mt-[0.15rem] text-[0.6875rem] text-[var(--color-text-muted)]">
                    <span className="uppercase tracking-wide">{tr("Declared tools")}</span>{" "}
                    <span translate="no">{s.declared_allowed_tools.join(", ")}</span>{" "}
                    <span title={tr("Declared for review only — fleet does not enforce a skill's allowed-tools. The real limits are the sandbox, MCP allowlist, and approval gate.")}>
                      {tr("(advisory)")}
                    </span>
                  </p>
                ) : null}
                {openSkill === s.name ? (
                  // The name check is a second guard on top of view()'s ticket:
                  // a body only ever renders under its own header.
                  detail && detail.name === s.name ? (
                    <pre className={SKILL_MD}>{detail.content}</pre>
                  ) : viewError && viewError.name === s.name ? (
                    <p role="alert" className={`${SKILL_BELOW} m-0 text-[0.74rem] text-[var(--color-danger)]`}>
                      {viewError.message}{" "}
                      <button
                        type="button"
                        className={btnClass({ sm: true, reveal: true })}
                        onClick={() => loadDetail(s.name)}
                      >
                        {tr("Retry")}
                      </button>
                    </p>
                  ) : (
                    <p className={`${SKILL_BELOW} m-0 text-[0.74rem] text-[var(--color-text-muted)]`}>{tr("Loading…")}</p>
                  )
                ) : null}
              </div>
            ))}
          </ConnRows>
        )}
      </ConnPanel>
    </SetSection>
  );
}
