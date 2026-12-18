import { sentenceStart, t as tr, tCount } from "@/app/lib/i18n";
// A patrol on Settings → Admin → Chats (ADR-0115): pause or resume it, edit
// its instructions (compare-and-swap on the prompt's sha256, with a diff
// before saving), or change its schedule (compare-and-swap on def_version,
// previewed by the server). Every change takes a reason and is noted in the
// chat.
//
// The reason and the open editors, with what is typed in them, are kept in
// the open chat's memory (usePageMemory), so a look at another tab does not
// close them or lose the edit; so is the flag that a change is on its way, so
// the panel does not come back offering to send it a second time.

import { useEffect, useMemo, useState } from "react";
import { errorMessage } from "@/app/shared/lib/errorMessage";
import { usePageMemory, usePageMemoryObject } from "@/app/shared/hooks/usePageMemory";
import { formatCompactCronCadence } from "@/app/shared/lib/patrolSchedule";
import { timeZoneOptions } from "@/app/shared/lib/timezones";
import { runStateLabel } from "@/app/shared/ui/StatusChip";
import { cn } from "@/lib/utils";

import { ConnBadge, SETTINGS_INPUT, btnClass } from "../../ui/atoms";
import { useDisabledKeepsFocus } from "@/hooks/use-disabled-keeps-focus";
import { ConnPanel, ConnPanelHead, ConnPanelSub } from "../../ui/panels";
import { formatRunTime, lineDiff, sendJSON, type AdminPatrol } from "./api";
import { Field, Status } from "./StepIn";

// The most lines the instructions diff draws.
export const DIFF_PREVIEW_LINES = 400;

// The instructions editor while it is open: the text being edited and what
// it started from. The chat is re-read every few seconds, so `patrol` may be
// newer than the text being edited: the diff and the compare-and-swap must use
// the text and sha256 the draft was made from, or a save would pass the check
// and overwrite a change someone else made meanwhile. `opened` tells one
// opening of the editor from another. `behind` is set when a save of this
// editor's own landed while it was typed in: the base moved to what the save
// left, and until the chat is read again `patrol` may still show the sha256
// from before it, which is not someone else's change.
type InstructionsEdit = { draft: string; basePrompt: string; baseSha: string; opened: number; behind?: string };

// The schedule editor while it is open, and the def_version it was opened on:
// previews and the save use that version, not a newer one a refresh brought
// in. `behind` as above, for the def_version.
type ScheduleEdit = { cron: string; zone: string; defVersion: number; opened: number; behind?: number };

// Whether an editor still holds what was sent. `behind` is left out: a read
// of the chat can clear it while a save is on its way, which is no edit.
const sameEdit = (a: { behind?: unknown } | null, b: { behind?: unknown } | null) =>
  JSON.stringify(a && { ...a, behind: undefined }) === JSON.stringify(b && { ...b, behind: undefined });
let openings = 0;

export function PatrolPanel({ patrol, onDone }: { patrol: AdminPatrol; onDone: () => void }) {
  const [edit, setEdit] = usePageMemoryObject<InstructionsEdit>(`patrol.${patrol.id}.instructions`);
  const [schedule, setSchedule] = usePageMemoryObject<ScheduleEdit>(`patrol.${patrol.id}.schedule`);
  const [reason, setReason] = usePageMemory<string>(`patrol.${patrol.id}.reason`, "");
  const [busy, setBusy] = usePageMemory<boolean>(`patrol.${patrol.id}.busy`, false);
  const [status, setStatus] = useState<{ text: string; error: boolean } | null>(null);
  const editing = edit !== null;
  const editingSchedule = schedule !== null;
  const draft = edit?.draft ?? "";
  const base = { prompt: edit?.basePrompt ?? "", sha: edit?.baseSha ?? "" };
  const diff = useMemo(() => (editing ? lineDiff(base.prompt, draft.trim()) : []), [editing, base.prompt, draft]);
  const promptMoved = editing && patrol.prompt_sha256 !== base.sha && patrol.prompt_sha256 !== edit?.behind;
  // Once the chat is read again past a save, `behind` has done its job.
  const editBehind = edit?.behind;
  useEffect(() => {
    if (editBehind !== undefined && patrol.prompt_sha256 !== editBehind) {
      setEdit((cur) => (cur && cur.behind === editBehind ? { ...cur, behind: undefined } : cur));
    }
  }, [editBehind, patrol.prompt_sha256, setEdit]);
  const scheduleBehind = schedule?.behind;
  useEffect(() => {
    if (scheduleBehind !== undefined && patrol.def_version !== scheduleBehind) {
      setSchedule((cur) => (cur && cur.behind === scheduleBehind ? { ...cur, behind: undefined } : cur));
    }
  }, [scheduleBehind, patrol.def_version, setSchedule]);
  const changedLines = diff.filter((d) => d.kind !== " ").length;
  // What the preview draws: changed lines with two lines of context, and no
  // more than DIFF_PREVIEW_LINES of them. A prompt too large to align comes
  // back as every old line removed and every new line added, which is tens of
  // thousands of rows for a 64 KiB prompt; drawing them all on each keystroke
  // would freeze the editor. The count above still says a change exists.
  const preview = useMemo(() => {
    const lines = diff
      .map((d, i) => ({ ...d, i }))
      .filter((d, i, all) => d.kind !== " " || all.slice(Math.max(0, i - 2), i + 3).some((x) => x.kind !== " "));
    return { lines: lines.slice(0, DIFF_PREVIEW_LINES), more: Math.max(0, lines.length - DIFF_PREVIEW_LINES) };
  }, [diff]);

  const patch = async (body: Record<string, unknown>, ok: string) => {
    // The editors as they were when the change was sent. A save that lands
    // closes its own editor only, and only if it still holds what was sent,
    // so what was typed or started since (after a look at another tab, say)
    // stays. The other editor stays open with what it holds: a Pause, a
    // Resume or the other editor's save is not a reason to throw it away.
    // The reason stays, as it always has, for the next change.
    const sent = { edit, schedule, version: patrol.def_version };
    const savesInstructions = typeof body.prompt === "string";
    const savesSchedule = typeof body.cron === "string";
    setBusy(true);
    try {
      const res = await sendJSON<{ patrol?: AdminPatrol }>(
        `/api/admin/patrols/${encodeURIComponent(patrol.id)}`,
        "PATCH",
        { ...body, reason },
      );
      const saved = res?.patrol;
      setStatus({ text: ok, error: false });
      // An editor this change leaves open (typed in while it was on its way,
      // or the other editor) now builds on what the change left, when
      // nothing else came in between (the compare-and-swap held, or
      // def_version moved by this change alone). Otherwise it would warn
      // about this very change, and its next save would be refused. Only a change of the definition (instructions
      // or schedule) moves def_version, by one; a pause or resume does not,
      // so a newer def_version after one is someone else's change. A schedule
      // save moves only the opening of the editor it was sent from: one
      // opened again meanwhile shows the schedule from before that save. An
      // instructions save changes no schedule, so a schedule editor opened
      // while it was on its way moves too.
      const definition = savesInstructions || savesSchedule;
      setEdit((cur) => {
        if (!savesInstructions) return cur;
        if (sameEdit(cur, sent.edit)) return null;
        if (cur && saved && sent.edit && cur.opened === sent.edit.opened) {
          return { ...cur, basePrompt: saved.prompt, baseSha: saved.prompt_sha256, behind: sent.edit.baseSha };
        }
        return cur;
      });
      setSchedule((cur) => {
        if (savesSchedule && sameEdit(cur, sent.schedule)) return null;
        if (
          cur &&
          saved &&
          definition &&
          (!savesSchedule || (sent.schedule && cur.opened === sent.schedule.opened)) &&
          cur.defVersion === sent.version &&
          saved.def_version === sent.version + 1
        ) {
          return { ...cur, defVersion: saved.def_version, behind: sent.version };
        }
        return cur;
      });
      onDone();
    } catch (err) {
      setStatus({ text: errorMessage(err, tr("The change failed")), error: true });
    } finally {
      setBusy(false);
    }
  };
  const live = patrol.status === "active" || patrol.status === "paused";
  // Unavailable while a change is on its way; a button pressed from the
  // keyboard keeps the focus meanwhile.
  const toggleButton = useDisabledKeepsFocus({
    disabled: busy || !reason.trim(),
    onClick: () =>
      void patch(
        { status: patrol.status === "active" ? "paused" : "active" },
        patrol.status === "active" ? tr("Patrol paused.") : tr("Patrol resumed."),
      ),
  });
  const saveInstructionsButton = useDisabledKeepsFocus({
    disabled: busy || changedLines === 0 || !reason.trim() || !draft.trim(),
    onClick: () => void patch({ prompt: draft, expect_sha256: base.sha }, tr("Instructions updated and noted in the chat.")),
  });
  return (
    <ConnPanel>
      <ConnPanelHead title={patrol.title || tr("Untitled patrol")}>
        <ConnBadge variant={patrol.status === "active" ? "success" : "neutral"}>{runStateLabel(patrol.status, "patrol")}</ConnBadge>
      </ConnPanelHead>
      <ConnPanelSub>
        {patrol.cron
          ? tr("{0} ({1}, {2}) · owner {3}", [formatCompactCronCadence(patrol.cron), patrol.cron, patrol.timezone, patrol.user_email])
          : tr("One-shot timer · owner {0}", [patrol.user_email])}
        {patrol.status === "active" && patrol.next_run_at ? tr(" · next run {0}", [formatRunTime(patrol.next_run_at, patrol.timezone)]) : ""}
      </ConnPanelSub>
      <Field label={tr("Reason")} hint={tr("recorded and shown in the chat")}>
        <input className={SETTINGS_INPUT} value={reason} onChange={(e) => setReason(e.target.value)} data-testid="admin-patrol-reason" />
      </Field>
      <div className="mt-2 flex flex-wrap gap-2">
        {live ? (
          <button type="button" className={btnClass({ sm: true, reveal: true })} {...toggleButton}>
            {patrol.status === "active" ? tr("Pause") : tr("Resume")}
          </button>
        ) : null}
        {live ? (
          <button
            type="button"
            className={btnClass({ sm: true, reveal: true })}
            onClick={() =>
              // Opening starts a fresh edit of the patrol as it stands now.
              setEdit(
                editing
                  ? null
                  : { draft: patrol.prompt, basePrompt: patrol.prompt, baseSha: patrol.prompt_sha256, opened: ++openings },
              )
            }
            aria-expanded={editing}
          >
            {editing ? tr("Cancel editing") : tr("Edit instructions")}
          </button>
        ) : null}
        {live && patrol.cron ? (
          <button
            type="button"
            className={btnClass({ sm: true, reveal: true })}
            onClick={() =>
              // Opening starts from the schedule as it stands now.
              setSchedule(
                editingSchedule
                  ? null
                  : { cron: patrol.cron ?? "", zone: patrol.timezone, defVersion: patrol.def_version, opened: ++openings },
              )
            }
            aria-expanded={editingSchedule}
          >
            {editingSchedule ? tr("Cancel schedule change") : tr("Change schedule")}
          </button>
        ) : null}
      </div>
      {/* The editors show while their buttons do (with Cancel): an edit kept
          for a patrol that has since ended, or a schedule change for one
          that no longer has a cron, is not shown. */}
      {live && patrol.cron && schedule ? (
        <ScheduleEditor
          patrol={patrol}
          edit={schedule}
          onEdit={(change) => setSchedule((cur) => (cur ? { ...cur, ...change } : cur))}
          canSave={!busy && Boolean(reason.trim())}
          onSave={(cron, timezone, defVersion) =>
            void patch({ cron, timezone, expect_def_version: defVersion }, tr("Schedule changed and noted in the chat."))
          }
        />
      ) : null}
      {live && editing ? (
        <div className="mt-3 grid gap-2">
          {promptMoved ? <StaleEdit /> : null}
          <textarea
            className={cn(SETTINGS_INPUT, "min-h-[16rem] font-mono text-[0.75rem]")}
            value={draft}
            onChange={(e) => {
              const value = e.target.value;
              setEdit((cur) => (cur ? { ...cur, draft: value } : cur));
            }}
            aria-label={tr("Patrol instructions")}
            data-testid="admin-patrol-prompt"
          />
          {changedLines > 0 ? (
            <pre className="m-0 max-h-72 overflow-auto whitespace-pre-wrap rounded-md border border-[var(--color-border)] p-2 font-mono text-[0.7rem] leading-[1.5] [overflow-wrap:anywhere]" data-testid="admin-patrol-diff">
              {preview.lines.map((d) => (
                <div
                  key={d.i}
                  className={d.kind === "-" ? "text-[var(--color-danger)]" : d.kind === "+" ? "text-[var(--color-success)]" : "text-[var(--color-text-muted)]"}
                >
                  {d.kind} {d.text}
                </div>
              ))}
              {preview.more > 0 ? (
                <div className="mt-1 text-[var(--color-text-muted)]" data-testid="admin-patrol-diff-more">
                  {tCount(
                    preview.more,
                    "… and 1 more line not shown. The whole change is saved.",
                    "… and {0} more lines not shown. The whole change is saved.",
                  )}
                </div>
              ) : null}
            </pre>
          ) : (
            <p className="m-0 text-[0.75rem] text-[var(--color-text-muted)]">{tr("No changes yet.")}</p>
          )}
          <div>
            <button type="button" className={btnClass({ variant: "primary", sm: true })} {...saveInstructionsButton}>
              {tr("Save instructions")}
            </button>
          </div>
        </div>
      ) : null}
      {status ? <div className="mt-2"><Status tone={status.error ? "error" : "ok"} text={status.text} /></div> : null}
    </ConnPanel>
  );
}

// StaleEdit warns that the patrol changed under an open editor. Saving is
// still possible and is refused by the server's compare-and-swap; the warning
// says why before the administrator finds out that way.
function StaleEdit() {
  return (
    <p role="alert" className="m-0 text-[0.75rem] text-[var(--color-danger)]" data-testid="admin-patrol-stale">
      {tr("This patrol changed while you were editing. Close the editor and open it again to start from the current version; saving now will be refused.")}
    </p>
  );
}

type SchedulePreviewResponse = { changed: boolean; next_runs?: number[]; preview: AdminPatrol };

// ScheduleEditor changes a patrol's cron and timezone. Every edit is checked
// by the server (a dry run of the same change: the cron parser, the timezone,
// the minimum interval, and the compare-and-swap on def_version) and answered
// with the next runs in the patrol's timezone, so what is previewed is what
// the scheduler will do. Save is offered only for the inputs that preview is for.
function ScheduleEditor({
  patrol,
  edit,
  onEdit,
  canSave,
  onSave,
}: {
  patrol: AdminPatrol;
  // The cron and timezone being edited, and the version this edit started
  // from (set when the editor was opened). Previews and the save use that
  // version, not a newer one a refresh brought in.
  edit: ScheduleEdit;
  onEdit: (change: Partial<ScheduleEdit>) => void;
  canSave: boolean;
  onSave: (cron: string, timezone: string, defVersion: number) => void;
}) {
  const { cron, zone, defVersion } = edit;
  const [preview, setPreview] = useState<{ cron: string; zone: string; changed: boolean; runs: number[]; timezone: string } | null>(null);
  const [previewError, setPreviewError] = useState<{ cron: string; zone: string; text: string } | null>(null);
  const zones = useMemo(() => timeZoneOptions(patrol.timezone), [patrol.timezone]);

  useEffect(() => {
    const want = { cron: cron.trim(), zone };
    if (!want.cron) return;
    let live = true;
    const timer = setTimeout(() => {
      sendJSON<SchedulePreviewResponse>(`/api/admin/patrols/${encodeURIComponent(patrol.id)}`, "PATCH", {
        cron: want.cron,
        timezone: want.zone,
        expect_def_version: defVersion,
        dry_run: true,
      })
        .then((res) => {
          if (!live || !res) return;
          setPreview({ ...want, changed: res.changed, runs: res.next_runs ?? [], timezone: res.preview?.timezone || want.zone });
          setPreviewError(null);
        })
        .catch((err: unknown) => {
          if (!live) return;
          setPreview(null);
          setPreviewError({ ...want, text: errorMessage(err, tr("The schedule could not be checked")) });
        });
    }, 350);
    return () => {
      live = false;
      clearTimeout(timer);
    };
  }, [cron, zone, patrol.id, defVersion]);

  const want = cron.trim();
  const current = preview && preview.cron === want && preview.zone === zone ? preview : null;
  const error = !want
    ? tr("Enter a cron expression.")
    : previewError && previewError.cron === want && previewError.zone === zone
      ? previewError.text
      : null;
  // Unavailable while a change is on its way (canSave); pressed from the
  // keyboard, it keeps the focus meanwhile.
  const saveButton = useDisabledKeepsFocus({
    disabled: !current?.changed || Boolean(error) || !canSave,
    onClick: () => onSave(want, zone, defVersion),
  });
  return (
    <div className="mt-3 grid gap-2" data-testid="admin-patrol-schedule">
      {patrol.def_version !== defVersion && patrol.def_version !== edit.behind ? <StaleEdit /> : null}
      <div className="grid gap-2 sm:grid-cols-2">
        <Field label={tr("Schedule (cron: minute hour day month weekday)")}>
          <input
            className={cn(SETTINGS_INPUT, "font-mono")}
            value={cron}
            onChange={(e) => onEdit({ cron: e.target.value })}
            spellCheck={false}
            data-testid="admin-patrol-cron"
          />
        </Field>
        <Field label={tr("Timezone")}>
          <select className={SETTINGS_INPUT} value={zone} onChange={(e) => onEdit({ zone: e.target.value })} data-testid="admin-patrol-timezone">
            {zones.map((z) => (
              <option key={z} value={z}>
                {z}
              </option>
            ))}
          </select>
        </Field>
      </div>
      <p className="m-0 text-[0.75rem] text-[var(--color-text-muted)]">
        {tr("Now: {0} ({1}, {2})", [formatCompactCronCadence(patrol.cron ?? ""), patrol.cron ?? "", patrol.timezone])}
      </p>
      {error ? (
        <Status tone="error" text={error} />
      ) : current ? (
        <div data-testid="admin-patrol-schedule-preview">
          <p className="m-0 text-[0.75rem] text-[var(--color-text-secondary)]">
            {current.changed
              ? tr("New: {0} ({1}, {2}). Next runs:", [formatCompactCronCadence(want), want, current.timezone])
              : tr("No changes yet. Next runs:")}
          </p>
          <ul className="m-0 mt-1 list-none p-0 font-mono text-[0.72rem] text-[var(--color-text-secondary)]">
            {/* Each run on a line of its own, so its weekday takes a capital ("Lun, …"). */}
            {current.runs.map((r) => (
              <li key={r}>{sentenceStart(formatRunTime(r, current.timezone))}</li>
            ))}
          </ul>
          {patrol.status !== "active" ? (
            <p className="m-0 mt-1 text-[0.72rem] text-[var(--color-text-muted)]">{tr("This patrol is paused: it runs on the new schedule once resumed.")}</p>
          ) : null}
        </div>
      ) : (
        <p className="m-0 text-[0.75rem] text-[var(--color-text-muted)]">{tr("Checking the schedule…")}</p>
      )}
      <div>
        <button type="button" className={btnClass({ variant: "primary", sm: true })} {...saveButton}>
          {tr("Save schedule")}
        </button>
      </div>
    </div>
  );
}
