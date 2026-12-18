import { formatBundlePersona } from "@/app/chat/ui/userPersonas";
import { rich } from "@/app/lib/i18n/rich";
import { t as tr } from "@/app/lib/i18n";
import { useEffect, useMemo, useRef, useState } from "react";

import { navigate } from "@/app/lib/navigation";
import { currentDefaultModel } from "@/app/lib/modelAliases";
import { PatrolSchedulePicker } from "@/app/shared/ui/PatrolSchedulePicker";
import { onRadioGroupKeyDown, radioTabIndex } from "@/app/shared/ui/radioGroupKeys";
import { btnClass, ConnBadge, InlineConfirmButton, RevealButton, SETTINGS_INPUT, FormActions, MissingFieldsHint, useFocusOnOpen } from "../ui/atoms";
import {
  ConnEmpty,
  ConnField,
  ConnPanel,
  ConnPanelHead,
  ConnPanelSub,
  ConnRows,
  SetSection,
} from "../ui/panels";
import { ClampText } from "../ui/atoms";
import {
  browserTimeZone,
  CADENCE_PRESETS,
  cadenceLabel,
  EMPTY_PERSONA,
  PERSONA_TEMPLATES,
  slugify,
  twinBuilderMessage,
  type PersonaAutonomy,
  type PersonaDraft,
  type PersonaPatrol,
} from "./personaTemplates";
import { responseErrorText } from "@/app/lib/responseError";
import { withCadenceZone } from "@/app/shared/lib/cadenceZone";
import { errorMessage } from "@/app/shared/lib/errorMessage";
import { createSchedule, runScheduleNow } from "@/app/shared/lib/patrolApi";
import { checkPatrolSchedule, patrolScheduleError } from "@/app/shared/lib/patrolScheduleRules";

// Personas (Settings → Personas, docs/USER-PERSONAS.md). A persona is how the
// assistant thinks, writes and patrols in chats you start with it. Three
// panels: the digital-twin builder (hands a ready-written request to the chat
// assistant, which drafts a persona with persona_studio), "Your personas" (the
// editor, review queue for drafts, and one-click Start chat / Start patrol),
// and the workspace personas yours can build on. Yours are private: only your
// own chats can use them.

type UserPersona = {
  id: string;
  name: string;
  ref: string;
  display_name: string;
  description: string;
  instructions: string;
  base_persona: string;
  kind: "assistant" | "twin";
  autonomy: PersonaAutonomy;
  patrols: PersonaPatrol[];
  status: "active" | "proposed";
  replaces_name?: string;
};

type ListResponse = {
  personas: UserPersona[];
  workspace_personas: string[];
  default: string;
};

const ROW =
  "grid gap-[0.45rem] border-b border-[var(--color-border-subtle)] px-[0.1rem] py-3 last:border-b-0";
const ROW_HEAD = "flex flex-wrap items-center gap-[0.55rem]";
const DESC = "text-[0.76rem]! leading-[1.55]!";
const MD =
  "mt-[0.15rem] max-h-[23rem] overflow-y-auto whitespace-pre-wrap [overflow-wrap:anywhere] rounded-[var(--radius-md)] border border-[var(--color-border)] bg-[var(--color-overlay-soft)] px-[0.95rem] py-[0.8rem] font-[family-name:var(--font-code)] text-[0.74rem] leading-[1.75] text-[var(--color-text-secondary)]";
const LOADING = "m-0 py-3 text-center text-[0.79rem] text-[var(--color-text-muted)]";
const HINT = "m-0 text-[0.72rem] text-[var(--color-text-muted)]";
const CHOICE =
  "grid cursor-pointer grid-cols-[auto_1fr] items-start gap-x-2 gap-y-[0.1rem] rounded-[var(--radius-md)] border border-[var(--color-border)] px-[0.7rem] py-[0.55rem] text-[0.78rem] text-[var(--color-text-secondary)] has-[:checked]:border-[var(--color-accent)] has-[:checked]:bg-[color-mix(in_srgb,var(--color-accent)_10%,transparent)]";

function titleCase(p: string): string {
  return formatBundlePersona(p);
}

/** Choice renders one radio card of a two-way setting. */
function Choice({
  name,
  checked,
  onChange,
  title,
  hint,
}: {
  name: string;
  checked: boolean;
  onChange: () => void;
  title: string;
  hint: string;
}) {
  return (
    <label className={CHOICE}>
      <input type="radio" name={name} checked={checked} onChange={onChange} className="row-span-2 mt-[0.2rem]" />
      <span className="font-medium text-[var(--color-text-primary)]">{title}</span>
      <span className="col-start-2 text-[0.72rem] text-[var(--color-text-muted)]">{hint}</span>
    </label>
  );
}

export default function PersonasPage() {
  const [personas, setPersonas] = useState<UserPersona[] | null>(null);
  const [workspace, setWorkspace] = useState<string[]>([]);
  const [defaultPersona, setDefaultPersona] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [draft, setDraft] = useState<PersonaDraft | null>(null);
  // Each suggested patrol's schedule against the server's rules: a save with
  // one the server would refuse is blocked here, with the reason under it.
  const patrolProblems = useMemo(
    () => (draft?.patrols ?? []).map((pt) => checkPatrolSchedule(pt.cron, (pt.timezone ?? "").trim() || "UTC")),
    [draft?.patrols],
  );
  const firstFieldRef = useFocusOnOpen<HTMLInputElement>(draft !== null, draft?.id ?? null);
  // The slug follows the display name until the user edits it by hand.
  const [slugTouched, setSlugTouched] = useState(false);
  const [notice, setNotice] = useState<string | null>(null);
  // ?review=<id> (the persona_studio tool's link) highlights that draft and
  // opens it.
  const [reviewId] = useState<string | null>(() =>
    typeof window === "undefined" ? null : new URLSearchParams(window.location.search).get("review"),
  );
  const [open, setOpen] = useState<string | null>(reviewId);
  const editorRef = useRef<HTMLDivElement | null>(null);

  // Twin builder
  const [about, setAbout] = useState("");
  const [useHistory, setUseHistory] = useState(true);
  const [twinAutonomy, setTwinAutonomy] = useState<PersonaAutonomy>("advise");

  const reload = () =>
    fetch("/api/user-personas", { cache: "no-store" })
      .then(async (res) => {
        if (!res.ok) throw new Error(await responseErrorText(res, tr("Failed to load your personas")));
        return (await res.json()) as ListResponse;
      })
      .then((data) => {
        setPersonas(data.personas ?? []);
        setWorkspace(data.workspace_personas ?? []);
        setDefaultPersona(data.default ?? "");
        setError(null);
      })
      .catch((e: unknown) => {
        setPersonas((prev) => prev ?? []);
        setError(errorMessage(e, tr("Failed to load your personas.")));
      });

  useEffect(() => {
    void reload();
  }, []);

  // Bring the draft a ?review= link names into view once the list is in.
  const reviewFound = Boolean(reviewId && personas?.some((p) => p.id === reviewId));
  useEffect(() => {
    if (reviewFound) {
      document.getElementById(`persona-${reviewId}`)?.scrollIntoView?.({ block: "center" });
    }
  }, [reviewFound, reviewId]);

  const openEditor = (d: PersonaDraft) => {
    setDraft(d);
    setSlugTouched(d.id !== "");
    setNotice(null);
    setTimeout(() => editorRef.current?.scrollIntoView?.({ behavior: "smooth", block: "nearest" }), 0);
  };

  const run = async (label: string, fn: () => Promise<void>) => {
    setBusy(true);
    setError(null);
    try {
      await fn();
    } catch (e: unknown) {
      setError(errorMessage(e, tr("{0} failed.", [label])));
    } finally {
      setBusy(false);
    }
  };

  const save = () =>
    run(tr("Save"), async () => {
      if (!draft) return;
      const isNew = draft.id === "";
      const res = await fetch(isNew ? "/api/user-personas" : `/api/user-personas/${encodeURIComponent(draft.id)}`, {
        method: isNew ? "POST" : "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          name: draft.name.trim(),
          display_name: draft.display_name.trim(),
          description: draft.description.trim(),
          instructions: draft.instructions,
          base_persona: draft.base_persona,
          kind: draft.kind,
          autonomy: draft.autonomy,
          patrols: draft.patrols.map((pt) => ({
            ...pt,
            timezone: (pt.timezone ?? "").trim() || "UTC",
          })),
        }),
      });
      if (!res.ok) throw new Error(await responseErrorText(res, tr("Save failed")));
      setNotice(isNew ? tr("Created “{0}”. Pick it from the persona menu in a new chat.", [draft.display_name.trim()]) : tr("Saved."));
      setDraft(null);
      await reload();
    });

  const approve = (p: UserPersona) =>
    run(tr("Approve"), async () => {
      const res = await fetch(`/api/user-personas/${encodeURIComponent(p.id)}/approve`, { method: "POST" });
      if (!res.ok) throw new Error(await responseErrorText(res, tr("Approve failed")));
      setNotice(p.replaces_name ? tr("Applied the edit to “{0}”.", [p.replaces_name]) : tr("“{0}” is ready to use.", [p.display_name]));
      await reload();
    });

  const remove = (p: UserPersona) =>
    run(tr("Delete"), async () => {
      const res = await fetch(`/api/user-personas/${encodeURIComponent(p.id)}`, { method: "DELETE" });
      if (!res.ok && res.status !== 204) throw new Error(await responseErrorText(res, tr("Delete failed")));
      await reload();
    });

  const startChat = (ref: string) => navigate(`/chat?persona=${encodeURIComponent(ref)}`);

  // startPatrol makes a new chat on the persona, attaches the suggested patrol
  // to it and runs the first check right away, then opens the chat. A persona
  // set to act on your behalf turns the chat's auto-approve on; one that
  // advises leaves approval cards in place.
  const startPatrol = (p: UserPersona, patrol: PersonaPatrol) =>
    run(tr("Start patrol"), async () => {
      // A saved suggestion passed the server's rules when it was saved; check
      // again before the chat is made, so a refusal never leaves one behind.
      const problem = patrolScheduleError(patrol.cron, patrol.timezone || "UTC");
      if (problem) throw new Error(problem);
      const convRes = await fetch("/api/conversations", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        // keep_title: the patrol's name stays the chat's name past its first run.
        body: JSON.stringify({ persona: p.ref, title: patrol.title, keep_title: true, model: currentDefaultModel() }),
      });
      if (!convRes.ok) throw new Error(await responseErrorText(convRes, tr("Could not create the patrol chat")));
      const conv = (await convRes.json()) as { id: string };
      const sched = await createSchedule(
        conv.id,
        {
          title: patrol.title,
          prompt: patrol.prompt,
          cron: patrol.cron,
          timezone: patrol.timezone || "UTC",
          auto_approve: p.autonomy === "act",
        },
        tr("Could not start the patrol"),
      );
      if (sched.schedule?.id) {
        // The first check runs now so the chat shows the persona at work;
        // a refusal here (e.g. a full queue) still leaves the patrol armed.
        await runScheduleNow(conv.id, sched.schedule.id).catch(() => undefined);
      }
      navigate(`/chat?c=${encodeURIComponent(conv.id)}`);
    });

  const buildTwin = () =>
    navigate(`/chat?draft=${encodeURIComponent(twinBuilderMessage({ about, useHistory, autonomy: twinAutonomy }))}`);

  const baseLabel = (base: string) => titleCase(base || defaultPersona || "default");

  const setPatrol = (i: number, patch: Partial<PersonaPatrol>) => {
    if (!draft) return;
    setDraft({ ...draft, patrols: draft.patrols.map((pt, j) => (j === i ? { ...pt, ...patch } : pt)) });
  };

  const pending = (personas ?? []).filter((p) => p.status === "proposed");

  return (
    <SetSection
      title={tr("Personas")}
      intro={
        <>
          {tr("A persona sets how the assistant works and writes. Make one that works like you, or one for a single job. Yours are private. Pick one from the persona menu when you start a chat.")}
        </>
      }
    >
      {error ? (
        <p role="alert" className="mb-4 text-[0.78rem] text-[var(--color-danger)]">
          {error}
        </p>
      ) : null}
      {notice ? (
        <p role="status" className="mb-4 text-[0.78rem] text-[var(--color-text-secondary)]">
          {notice}
        </p>
      ) : null}

      <ConnPanel>
        <ConnPanelHead title={tr("Build your digital twin")} />
        <ConnPanelSub>
          {tr("Tell the assistant about yourself and it drafts a persona that thinks, prioritizes and writes like you — with suggested patrols for the checks you repeat. Nothing is saved until you approve the draft here.")}
        </ConnPanelSub>
        <div className="grid gap-[0.75rem]">
          <ConnField label={tr("About you — your role, what you watch, how you decide, how you like things written")}>
            <textarea
              id="twinAbout"
              className={`${SETTINGS_INPUT} min-h-[5.5rem]! resize-y pt-[0.55rem]! text-[0.85rem]!`}
              placeholder={tr("I run programmatic deals for retail clients. I check pacing and margin every morning, flag anything under 80% of target, and like short bullet summaries with the number first.")}
              value={about}
              onChange={(e) => setAbout(e.target.value)}
            />
          </ConnField>
          <label className="flex cursor-pointer items-center gap-2 text-[0.78rem] text-[var(--color-text-secondary)]">
            <input type="checkbox" className="size-4 shrink-0" checked={useHistory} onChange={(e) => setUseHistory(e.target.checked)} />
            <span>
              {tr("Learn from my recent chats — the assistant reads only the messages you typed (not its replies, and never lockdown chats)")}
            </span>
          </label>
          <div className="grid gap-2 sm:grid-cols-2" role="radiogroup" aria-label={tr("What your twin may do")}>
            <Choice
              name="twinAutonomy"
              checked={twinAutonomy === "advise"}
              onChange={() => setTwinAutonomy("advise")}
              title={tr("Suggest actions")}
              hint={tr("Analyzes and recommends; you approve anything it does.")}
            />
            <Choice
              name="twinAutonomy"
              checked={twinAutonomy === "act"}
              onChange={() => setTwinAutonomy("act")}
              title={tr("Act on my behalf")}
              hint={tr("Handles routine actions itself; patrols run with auto-approve on.")}
            />
          </div>
          <div className="flex flex-wrap justify-end gap-2">
            <button
              type="button"
              className={btnClass({ sm: true, reveal: true })}
              disabled={busy}
              onClick={() => {
                const t = PERSONA_TEMPLATES[0].draft();
                openEditor({ ...EMPTY_PERSONA, ...t, name: slugify(t.display_name ?? ""), autonomy: twinAutonomy });
              }}
            >
              {tr("Write it myself")}
            </button>
            <button type="button" className={btnClass({ variant: "primary" })} disabled={busy} onClick={buildTwin}>
              {tr("Build with the assistant")}
            </button>
          </div>
          <p className={HINT}>
            {tr("Opens a new chat with your request ready to send. The assistant asks a few questions, then stages a draft persona below for you to approve.")}
          </p>
        </div>
      </ConnPanel>

      <ConnPanel>
        <ConnPanelHead title={tr("Your personas")}>
          <RevealButton
            open={draft !== null}
            closedLabel={tr("New persona")}
            disabled={busy}
            testId="new-persona"
            onClick={() => (draft ? setDraft(null) : openEditor({ ...EMPTY_PERSONA }))}
          />
        </ConnPanelHead>
        <ConnPanelSub>
          {tr("Drafts the assistant proposes wait here for your review. Editing a persona changes every chat that uses it from its next turn.")}
        </ConnPanelSub>

        {draft ? (
          <div
            ref={editorRef}
            data-testid="persona-editor"
            className="mb-3 grid gap-[0.75rem] border-b border-[var(--color-border-subtle)] pb-4"
          >
            {draft.id === "" ? (
              <div className="flex flex-wrap items-center gap-2">
                <span className="text-[0.72rem] font-medium text-[var(--color-text-secondary)]">{tr("Start from")}</span>
                {PERSONA_TEMPLATES.map((t) => (
                  <button
                    key={t.id}
                    type="button"
                    title={t.hint}
                    className={btnClass({ sm: true, reveal: true })}
                    onClick={() => {
                      const d = t.draft();
                      setDraft({ ...EMPTY_PERSONA, ...d, name: slugify(d.display_name ?? "") });
                      setSlugTouched(false);
                    }}
                  >
                    {t.label}
                  </button>
                ))}
              </div>
            ) : null}
            <div className="flex flex-wrap gap-[0.75rem]">
              <ConnField label={tr("Display name")} grow>
                <input
                  ref={firstFieldRef}
                  id="personaDisplayName"
                  className={SETTINGS_INPUT}
                  placeholder={tr("My Twin")}
                  value={draft.display_name}
                  onChange={(e) =>
                    setDraft({
                      ...draft,
                      display_name: e.target.value,
                      name: draft.id === "" && !slugTouched ? slugify(e.target.value) : draft.name,
                    })
                  }
                />
              </ConnField>
              <ConnField label={draft.id === "" ? tr("Short name (lowercase-kebab)") : tr("Short name (fixed — chats refer to it)")}>
                <input
                  id="personaName"
                  className={SETTINGS_INPUT}
                  placeholder="my-twin"
                  // An example of a persona's short name: an identifier.
                  translate="no"
                  value={draft.name}
                  readOnly={draft.id !== ""}
                  onChange={(e) => {
                    setSlugTouched(true);
                    setDraft({ ...draft, name: e.target.value });
                  }}
                />
              </ConnField>
            </div>
            <ConnField label={tr("One line — what it's for")}>
              <input
                id="personaDescription"
                className={SETTINGS_INPUT}
                placeholder={tr("Watches my deals and drafts updates in my voice.")}
                value={draft.description}
                onChange={(e) => setDraft({ ...draft, description: e.target.value })}
              />
            </ConnField>
            <div className="grid gap-2 sm:grid-cols-2" role="radiogroup" aria-label={tr("Kind")}>
              <Choice
                name="personaKind"
                checked={draft.kind === "twin"}
                onChange={() => setDraft({ ...draft, kind: "twin" })}
                title={tr("Digital twin")}
                hint={tr("Thinks, prioritizes and writes the way you would.")}
              />
              <Choice
                name="personaKind"
                checked={draft.kind === "assistant"}
                onChange={() => setDraft({ ...draft, kind: "assistant" })}
                title={tr("Specialist assistant")}
                hint={tr("A helper set up for one kind of work.")}
              />
            </div>
            <div className="grid gap-2 sm:grid-cols-2" role="radiogroup" aria-label={tr("What it may do")}>
              <Choice
                name="personaAutonomy"
                checked={draft.autonomy === "advise"}
                onChange={() => setDraft({ ...draft, autonomy: "advise" })}
                title={tr("Suggest actions")}
                hint={tr("Analyzes and recommends; you approve anything it does.")}
              />
              <Choice
                name="personaAutonomy"
                checked={draft.autonomy === "act"}
                onChange={() => setDraft({ ...draft, autonomy: "act" })}
                title={tr("Act on my behalf")}
                hint={tr("Handles routine actions itself; patrols run with auto-approve on.")}
              />
            </div>
            <ConnField label={tr("Builds on (its expertise and tool access carry over)")}>
              <select
                id="personaBase"
                className={SETTINGS_INPUT}
                value={draft.base_persona}
                onChange={(e) => setDraft({ ...draft, base_persona: e.target.value })}
              >
                <option value="">{tr("Workspace default ({0})", [baseLabel("")])}</option>
                {workspace.map((w) => (
                  <option key={w} value={w}>
                    {titleCase(w)}
                  </option>
                ))}
              </select>
            </ConnField>
            <ConnField label={tr("Instructions (markdown — role, priorities, decision rules, voice, what never to do)")}>
              <textarea
                id="personaInstructions"
                className={`${SETTINGS_INPUT} min-h-[11rem]! resize-y pt-[0.55rem]! font-[family-name:var(--font-code)] text-[0.76rem]! leading-[1.6]`}
                placeholder={tr("## Who I am\n- …\n\n## How I decide\n- …")}
                value={draft.instructions}
                onChange={(e) => setDraft({ ...draft, instructions: e.target.value })}
              />
            </ConnField>

            <fieldset className="grid gap-[0.6rem] rounded-[var(--radius-md)] border border-[var(--color-border-subtle)] px-[0.8rem] pb-[0.8rem] pt-[0.4rem]">
              <legend className="px-1 text-[0.72rem] font-medium text-[var(--color-text-secondary)]">
                {tr("Suggested patrols")}
              </legend>
              <p className={HINT}>
                {tr("Checks this persona can run on a schedule. Nothing runs until you press Start patrol on the persona's card.")}
              </p>
              {draft.patrols.map((pt, i) => {
                return (
                  <div
                    key={i}
                    data-testid={`patrol-row-${i}`}
                    className="grid gap-[0.55rem] border-t border-[var(--color-border-subtle)] pt-[0.65rem] first-of-type:border-t-0"
                  >
                    <ConnField label={tr("Title")} grow>
                      <input
                        className={SETTINGS_INPUT}
                        value={pt.title}
                        placeholder={tr("Morning pacing sweep")}
                        onChange={(e) => setPatrol(i, { title: e.target.value })}
                      />
                    </ConnField>
                    <div className="grid gap-1.5">
                      <span id={`persona-patrol-presets-${i}`} className="text-[0.72rem] font-medium text-[var(--color-text-secondary)]">
                        {tr("Quick presets")}
                      </span>
                      {/* One choice, so a radio group: one Tab stop, the arrow
                          keys move it. A schedule set in the picker below may
                          match none of them. */}
                      <div className="flex flex-wrap gap-1" role="radiogroup" aria-labelledby={`persona-patrol-presets-${i}`}>
                        {CADENCE_PRESETS.map((c, k) => {
                          const active = pt.cron.trim() === c.cron;
                          return (
                            <button
                              key={c.cron}
                              type="button"
                              role="radio"
                              aria-checked={active}
                              tabIndex={radioTabIndex(k, CADENCE_PRESETS.findIndex((p) => p.cron === pt.cron.trim()))}
                              onKeyDown={onRadioGroupKeyDown}
                              onClick={() => setPatrol(i, { cron: c.cron })}
                              className={`rounded-full border px-2.5 py-0.5 text-[0.72rem] font-medium transition ${
                                active
                                  ? "border-[var(--color-accent)] bg-[color-mix(in_srgb,var(--color-accent)_16%,transparent)] text-[var(--color-text-primary)]"
                                  : "border-[var(--color-border)] bg-[var(--color-surface-1)] text-[var(--color-text-secondary)] hover:border-[var(--color-border-strong)]"
                              }`}
                            >
                              {c.label}
                            </button>
                          );
                        })}
                      </div>
                    </div>
                    <PatrolSchedulePicker
                      cron={pt.cron}
                      timezone={pt.timezone || "UTC"}
                      onChangeCron={(nextCron) => setPatrol(i, { cron: nextCron })}
                      onChangeTimezone={(nextTz) => setPatrol(i, { timezone: nextTz })}
                      testIdPrefix={`persona-patrol-schedule-${i}`}
                      problem={patrolProblems[i] ?? null}
                    />
                    <ConnField label={tr("What to do each time")}>
                      <textarea
                        className={`${SETTINGS_INPUT} min-h-[4rem]! resize-y pt-[0.55rem]! text-[0.82rem]!`}
                        value={pt.prompt}
                        placeholder={tr("Check pacing on my top deals and flag anything under 80% of target.")}
                        onChange={(e) => setPatrol(i, { prompt: e.target.value })}
                      />
                    </ConnField>
                    <div className="flex justify-end">
                      <button
                        type="button"
                        className={btnClass({ sm: true, danger: true })}
                        onClick={() => setDraft({ ...draft, patrols: draft.patrols.filter((_, j) => j !== i) })}
                      >
                        {tr("Remove patrol")}
                      </button>
                    </div>
                  </div>
                );
              })}
              {draft.patrols.length < 8 ? (
                <div>
                  <button
                    type="button"
                    className={btnClass({ sm: true, reveal: true })}
                    onClick={() =>
                      setDraft({
                        ...draft,
                        patrols: [
                          ...draft.patrols,
                          { title: "", cron: "0 9 * * 1-5", timezone: browserTimeZone(), prompt: "" },
                        ],
                      })
                    }
                  >
                    {tr("Add a patrol")}
                  </button>
                </div>
              ) : null}
            </fieldset>

            <FormActions
              className="mt-[0.1rem]"
              hint={
                  <MissingFieldsHint
                    id="personaMissing"
                    // `name` is the short name (the second field); the display
                    // name is not required.
                    missing={[
                      ...(draft.name.trim() ? [] : [tr("Short name")]),
                      ...(draft.instructions.trim() ? [] : [tr("Instructions")]),
                    ]}
                    invalid={patrolProblems.flatMap((problem, i) => (problem ? [tr("Patrol {0} schedule", [i + 1])] : []))}
                  />
              }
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
                disabled={busy || !draft.name.trim() || !draft.instructions.trim() || patrolProblems.some(Boolean)}
                aria-describedby={
                  draft.name.trim() && draft.instructions.trim() && !patrolProblems.some(Boolean) ? undefined : "personaMissing"
                }
                onClick={() => void save()}
              >
                {draft.id === "" ? tr("Create persona") : tr("Save changes")}
              </button>
            </FormActions>
          </div>
        ) : null}

        {pending.length > 0 ? (
          <p className="mb-2 text-[0.76rem] text-[var(--color-text-secondary)]">
        {pending.length === 1 ? tr("1 draft is waiting for your review.") : tr("{0} drafts are waiting for your review.", [pending.length])}
      </p>
        ) : null}

        {personas === null ? (
          <p className={LOADING}>{tr("Loading…")}</p>
        ) : personas.length === 0 && !draft ? (
          <ConnEmpty>
            {tr("No personas yet — build your digital twin above, or start from a template with New persona.")}
          </ConnEmpty>
        ) : (
          <ConnRows>
            {personas.map((p) => {
              const proposed = p.status === "proposed";
              return (
                <div
                  key={p.id}
                  id={`persona-${p.id}`}
                  data-testid={`persona-row-${p.name}`}
                  className={`${ROW} ${p.id === reviewId ? "rounded-[var(--radius-md)] bg-[color-mix(in_srgb,var(--color-accent)_8%,transparent)]" : ""}`}
                >
                  <div className={ROW_HEAD}>
                    {/* A name is a value: it may shrink and break, so one long
                        word cannot widen the row (and the page with it). */}
                    <span className="min-w-0 text-[0.88rem] font-semibold text-[var(--color-text-primary)] [overflow-wrap:anywhere]">
                      {p.display_name}
                    </span>
                    <ConnBadge variant={p.kind === "twin" ? "overridden" : "neutral"}>
                      {p.kind === "twin" ? tr("Digital twin") : tr("Assistant")}
                    </ConnBadge>
                    <ConnBadge variant="neutral">{p.autonomy === "act" ? tr("Acts for you") : tr("Suggests actions")}</ConnBadge>
                    {proposed ? (
                      <ConnBadge variant="warn">
                        <span className="truncate">
                          {p.replaces_name ? tr("Proposed edit to {0}", [p.replaces_name]) : tr("Proposed — review it")}
                        </span>
                      </ConnBadge>
                    ) : null}
                    <span className="ml-auto inline-flex flex-wrap gap-[0.35rem]">
                      {proposed ? (
                        <button
                          type="button"
                          className={btnClass({ sm: true, variant: "primary" })}
                          disabled={busy}
                          onClick={() => void approve(p)}
                        >
                          {tr("Approve")}
                        </button>
                      ) : (
                        <>
                          <button
                            type="button"
                            className={btnClass({ sm: true, reveal: true })}
                            disabled={busy}
                            onClick={() => startChat(p.ref)}
                          >
                            {tr("Start chat")}
                          </button>
                          <button
                            type="button"
                            className={btnClass({ sm: true, reveal: true })}
                            disabled={busy}
                            onClick={() =>
                              openEditor({
                                id: p.id,
                                name: p.name,
                                display_name: p.display_name,
                                description: p.description,
                                instructions: p.instructions,
                                base_persona: p.base_persona,
                                kind: p.kind,
                                autonomy: p.autonomy,
                                patrols: p.patrols ?? [],
                              })
                            }
                          >
                            {tr("Edit")}
                          </button>
                        </>
                      )}
                      <button
                        type="button"
                        className={btnClass({ sm: true, reveal: true })}
                        aria-expanded={open === p.id}
                        onClick={() => setOpen(open === p.id ? null : p.id)}
                      >
                        {open === p.id ? tr("Hide") : tr("View")}
                      </button>
                      <InlineConfirmButton label={proposed ? tr("Discard") : tr("Delete")} onConfirm={() => void remove(p)} disabled={busy} />
                    </span>
                  </div>
                  {p.description ? <ClampText text={p.description} className={DESC} /> : null}
                  <p className={HINT}>
        {rich("Builds on {0}", baseLabel(p.base_persona))}
      </p>
                  {open === p.id ? <pre className={MD}>{p.instructions}</pre> : null}
                  {p.patrols && p.patrols.length > 0 ? (
                    <ul className="m-0 grid list-none gap-[0.35rem] p-0" aria-label={tr("Suggested patrols for {0}", [p.display_name])}>
                      {p.patrols.map((pt, i) => (
                        <li
                          key={i}
                          className="flex flex-wrap items-center gap-2 rounded-[var(--radius-md)] border border-[var(--color-border-subtle)] px-[0.65rem] py-[0.45rem] text-[0.76rem]"
                        >
                          <span className="min-w-0 font-medium text-[var(--color-text-primary)] [overflow-wrap:anywhere]">{pt.title}</span>
                          <span className="text-[var(--color-text-muted)]">
                            {/* The zone it starts in: its own, else UTC (startPatrol). */}
                            {withCadenceZone(cadenceLabel(pt.cron), pt.cron, pt.timezone || "UTC")}
                          </span>
                          {!proposed ? (
                            <button
                              type="button"
                              className={`ml-auto ${btnClass({ sm: true, reveal: true })}`}
                              disabled={busy}
                              title={tr("Opens a new chat with this persona, starts the patrol and runs the first check now")}
                              onClick={() => void startPatrol(p, pt)}
                            >
                              {tr("Start patrol")}
                            </button>
                          ) : null}
                          {open === p.id ? (
                            <span className="basis-full text-[0.74rem] text-[var(--color-text-secondary)]">{pt.prompt}</span>
                          ) : null}
                        </li>
                      ))}
                    </ul>
                  ) : null}
                </div>
              );
            })}
          </ConnRows>
        )}
      </ConnPanel>

      <ConnPanel>
        <ConnPanelHead title={tr("Workspace personas")} />
        <ConnPanelSub>
          {tr("Set up by your workspace for everyone. Customize one to start your own persona from it — its expertise and tool access carry over.")}
        </ConnPanelSub>
        {workspace.length === 0 ? (
          <ConnEmpty>{tr("No workspace personas are installed.")}</ConnEmpty>
        ) : (
          <ConnRows>
            {workspace.map((w) => (
              <div key={w} data-testid={`workspace-persona-${w}`} className={ROW}>
                <div className={ROW_HEAD}>
                  <span className="text-[0.85rem] font-medium text-[var(--color-text-primary)]">{titleCase(w)}</span>
                  {w === defaultPersona ? <ConnBadge variant="success">{tr("Default\u0004persona")}</ConnBadge> : null}
                  <span className="ml-auto inline-flex gap-[0.35rem]">
                    <button
                      type="button"
                      className={btnClass({ sm: true, reveal: true })}
                      disabled={busy}
                      onClick={() => startChat(w)}
                    >
                      {tr("Start chat")}
                    </button>
                    <button
                      type="button"
                      className={btnClass({ sm: true, reveal: true })}
                      disabled={busy}
                      onClick={() =>
                        openEditor({
                          ...EMPTY_PERSONA,
                          display_name: tr("My {0}", [titleCase(w)]),
                          name: slugify(`my ${w}`),
                          base_persona: w,
                          instructions: tr("Build on the {0} persona, and:\n\n- …", [titleCase(w)]),
                        })
                      }
                    >
                      {tr("Customize")}
                    </button>
                  </span>
                </div>
              </div>
            ))}
          </ConnRows>
        )}
      </ConnPanel>
    </SetSection>
  );
}
