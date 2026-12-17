import { rich } from "@/app/lib/i18n/rich";
import { t as tr } from "@/app/lib/i18n";
import { useEffect, useId, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { conversationApiUrl } from "@/app/lib/conversationApiUrl";
import { CloseButton } from "@/app/shared/ui/CloseButton";
import { Icon } from "@/app/shared/ui/Icon";
import {
  orchestratorApi,
  type PromptLibraryWrite,
} from "@/app/shared/lib/orchestratorApi";
import { useDialogA11y } from "@/app/shared/ui/useDialogA11y";
import { responseErrorText } from "@/app/lib/responseError";
import { errorMessage } from "@/app/shared/lib/errorMessage";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";

// SavePromptDialog — "Save as workflow…". It asks the server to turn the
// WHOLE conversation into a reusable workflow template (a host-side model
// call — the same synthesis pattern as "Make recurring task…"), then shows
// the draft in this editable form so the user reviews and trims it BEFORE
// anything is saved. Saving goes through the orchestrator's existing
// POST /prompts, so permissions and the library list behave exactly as if the
// entry were authored by hand.
//
// What comes back is a procedure, not a question: objective, inputs as
// fillable placeholders, the numbered steps with the tools each used, the
// output shape, and the pitfalls. That is what makes a good chat worth
// keeping — a teammate can run it next quarter against different inputs.
//
// Not on the shared DialogShell (the B-2 pass), deliberately: this is the
// full-bleed "sheet" shape, not a centred panel — it portals to <body>, fills
// the viewport below sm:, carries its own header bar and a backdrop that is
// not click-to-dismiss, and traps Tab through useDialogA11y. Its panel is
// already opaque (--color-surface-1), which is the defect that pass fixed, so
// moving it onto the shell would only buy props that switch the shell's
// defaults back off. PromptLibrary, DownloadChatDialog and SavePromptDialog
// share this shape with each other.
// Saving one exchange, or one refined ask, would keep the answer and lose the
// method, so the synthesis always reads the entire conversation.

type Props = {
  conversationId: string;
  conversationTitle: string;
  onClose: () => void;
};

type Phase = "loading" | "edit" | "saved";
type SaveTargetKind = "prompt" | "skill";

function toSkillSlug(raw: string): string {
  const slug = raw
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 64)
    .replace(/-+$/g, "");
  return slug || "custom-workflow";
}

const FIELD =
  "w-full rounded-md border border-[var(--color-border)] bg-[var(--color-surface-2)] px-3 py-2 text-sm text-[var(--color-text-primary)] outline-none placeholder:text-[var(--color-text-muted)] focus:border-[var(--color-accent)]";

export function SavePromptDialog({
  conversationId,
  conversationTitle,
  onClose,
}: Props) {
  const [phase, setPhase] = useState<Phase>("loading");
  const [targetKind, setTargetKind] = useState<SaveTargetKind>("prompt");
  const [skillName, setSkillName] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);
  const [draft, setDraft] = useState<PromptLibraryWrite>({
    name: "",
    description: "",
    content: "",
    visibility: "private",
  });
  // Bumped by the Retry button to re-run the distillation effect.
  const [attempt, setAttempt] = useState(0);
  const shareId = useId();
  const modalRef = useRef<HTMLDivElement | null>(null);

  useDialogA11y(true, modalRef, onClose);

  useEffect(() => {
    // No synchronous setState here (strict react-hooks rule): the initial
    // state is already "loading", and the Retry button resets phase/error in
    // its click handler before bumping `attempt`.
    const controller = new AbortController();
    let cancelled = false;
    (async () => {
      try {
        const url = conversationApiUrl(conversationId, "/suggest-prompt");
        if (!url) throw new Error(tr("This chat has an invalid id."));
        const response = await fetch(url, {
          method: "POST",
          signal: controller.signal,
        });
        if (!response.ok) {
          throw new Error(
            await responseErrorText(response, tr("distill failed")),
          );
        }
        const body = (await response.json()) as {
          name?: string;
          description?: string;
          content?: string;
        };
        if (cancelled) return;
        setDraft({
          name: body.name ?? "",
          description: body.description ?? "",
          content: body.content ?? "",
          visibility: "private",
        });
        setSkillName(toSkillSlug(body.name ?? ""));
        setPhase("edit");
      } catch (err) {
        if (cancelled || controller.signal.aborted) return;
        setError(
          errorMessage(err, tr("Could not build a workflow from this conversation")),
        );
        setPhase("edit");
      }
    })();
    return () => {
      cancelled = true;
      controller.abort();
    };
  }, [conversationId, attempt]);

  const save = async () => {
    setSaving(true);
    setError(null);
    try {
      if (targetKind === "skill") {
        const cleanSlug = toSkillSlug(skillName || draft.name);
        const cleanDesc = (draft.description || draft.name)
          .replace(/\s+/g, " ")
          .trim();
        const res = await fetch("/api/user-skills", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({
            name: cleanSlug,
            description: cleanDesc,
            body: draft.content,
            visibility: draft.visibility ?? "private",
          }),
        });
        if (!res.ok) {
          throw new Error(
            await responseErrorText(res, tr("Could not save skill")),
          );
        }
        setSkillName(cleanSlug);
      } else {
        await orchestratorApi.createPrompt(draft);
      }
      setPhase("saved");
    } catch (err) {
      setError(errorMessage(err, tr("Could not save workflow")));
    } finally {
      setSaving(false);
    }
  };

  // Distillation failed and there's nothing to edit yet → offer a retry
  // instead of an empty form.
  const distillFailed = phase === "edit" && error !== null && !draft.content;

  return createPortal(
    <div
      className="fixed inset-0 z-[1200] flex items-center justify-center bg-[var(--color-overlay-strong)] p-0 sm:p-4"
      role="dialog"
      aria-modal="true"
      aria-label={tr("Save as workflow")}
    >
      <div
        ref={modalRef}
        className="flex h-[100dvh] w-full flex-col overflow-hidden border border-[var(--color-border-strong)] bg-[var(--color-surface-1)] shadow-2xl sm:h-auto sm:max-h-[min(44rem,92vh)] sm:w-[min(42rem,96vw)] sm:rounded-xl"
      >
        <div className="flex flex-wrap items-center gap-3 border-b border-[var(--color-border)] bg-[var(--gradient-surface-panel)] px-4 py-3">
          <span
            aria-hidden="true"
            className="flex h-9 w-9 shrink-0 items-center justify-center rounded-[var(--radius-md)] bg-[color-mix(in_srgb,var(--color-accent)_16%,transparent)] text-[var(--color-accent)]"
          >
            <Icon name="book" className="size-4.5" />
          </span>
          {/* The title is ours: it wraps between words and is never narrower
              than its longest one; the line under it is cut short in its box
              and never widens the header (docs/WEB-UI-RULES.md, "Heading rows"). */}
          <div className="flex-1">
            <h2 className="m-0 text-base font-semibold text-[var(--color-text-primary)]">
              {tr("Save as workflow")}
            </h2>
            <p className="m-0 truncate text-xs [contain:inline-size] text-[var(--color-text-muted)]">
        {rich("From “{0}”", conversationTitle)}
      </p>
          </div>
          <CloseButton label={tr("Close save-workflow dialog")} onClick={onClose} />
        </div>

        <div className="min-h-0 flex-1 overflow-y-auto px-4 py-4">
          {phase === "loading" ? (
            <div
              className="flex flex-col items-center gap-2 py-12 text-sm text-[var(--color-text-muted)]"
              data-testid="save-prompt-loading"
            >
              <span
                aria-hidden="true"
                className="size-5 animate-spin rounded-full border-2 border-[var(--color-border-strong)] border-t-[var(--color-accent)]"
              />
              {tr("Reading the whole chat and writing it up as a reusable workflow…")}
            </div>
          ) : phase === "saved" ? (
            <div
              className="flex flex-col items-center gap-3 py-12 text-center"
              data-testid="save-prompt-saved"
            >
              <span
                aria-hidden="true"
                className="flex h-10 w-10 items-center justify-center rounded-full bg-[var(--color-status-success-bg)] text-[var(--color-status-success-fg)]"
              >
                <Icon name="check" className="size-5" />
              </span>
              <p className="m-0 text-sm text-[var(--color-text-primary)]">
                {targetKind === "skill"
                  ? tr("Saved skill “/{0}”{1}.", [skillName || toSkillSlug(draft.name), draft.visibility === "workspace" ? tr(" (shared with workspace)") : ""])
                  : tr("Saved “{0}” to your library.", [draft.name.trim() || "workflow"])}
              </p>
              <p className="m-0 text-xs text-[var(--color-text-muted)]">
                {targetKind === "skill"
                  ? tr("Invoke it in chat with /{0}, or manage it under Settings → Skills.", [skillName || toSkillSlug(draft.name)])
                  : tr("Find it under the book icon next to the message box.")}
              </p>
            </div>
          ) : distillFailed ? (
            <div className="flex flex-col items-center gap-3 py-12 text-center">
              <p className="m-0 max-w-96 text-sm text-[var(--color-status-error-fg)]">
                {error}
              </p>
              <Button
                type="button"
                variant="secondary"
                onClick={() => {
                  setPhase("loading");
                  setError(null);
                  setAttempt((a) => a + 1);
                }}
              >
                {tr("Try again")}
              </Button>
            </div>
          ) : (
            <div className="grid gap-3">
              <p className="m-0 text-xs text-[var(--color-text-muted)]">
        {rich("Written up from the whole conversation — the steps, the tools each one used, and what to watch out for. Fill-in points are marked in {0}. Review and edit it before saving; nothing is stored until you do.", <code>[BRACKETS]</code>)}
      </p>
              <div
                role="radiogroup"
                aria-label={tr("Save destination")}
                className="grid grid-cols-1 gap-2 sm:grid-cols-2"
              >
                <label
                  className={`flex cursor-pointer items-start gap-2 rounded-md border px-3 py-2 text-xs ${
                    targetKind === "prompt"
                      ? "border-[var(--color-accent)] bg-[color-mix(in_srgb,var(--color-accent)_10%,var(--color-surface-2))]"
                      : "border-[var(--color-border)] bg-[var(--color-surface-2)]"
                  }`}
                >
                  <input
                    type="radio"
                    name="saveTargetKind"
                    value="prompt"
                    checked={targetKind === "prompt"}
                    onChange={() => setTargetKind("prompt")}
                    className="mt-0.5"
                  />{" "}
                  {tr("Prompt Library workflow — Pick from the book icon in Chat & Background tasks")}
                </label>
                <label
                  className={`flex cursor-pointer items-start gap-2 rounded-md border px-3 py-2 text-xs ${
                    targetKind === "skill"
                      ? "border-[var(--color-accent)] bg-[color-mix(in_srgb,var(--color-accent)_10%,var(--color-surface-2))]"
                      : "border-[var(--color-border)] bg-[var(--color-surface-2)]"
                  }`}
                >
                  <input
                    type="radio"
                    name="saveTargetKind"
                    value="skill"
                    checked={targetKind === "skill"}
                    onChange={() => {
                      setTargetKind("skill");
                      if (!skillName) setSkillName(toSkillSlug(draft.name));
                    }}
                    className="mt-0.5"
                  />{" "}
                  {tr("Agent Skill (/")}{skillName || toSkillSlug(draft.name)}{tr(") — Auto-loaded by the agent when relevant or via /skill-name")}
                </label>
              </div>
              {targetKind === "skill" ? (
                <label className="grid gap-1 text-sm">
                  {tr("Skill slash-command name")}{" "}
                  <span className="text-xs text-[var(--color-text-muted)]">
        {rich("Lowercase kebab-case (a-z, 0-9, hyphens), invoked as {0}", <code>/{skillName || toSkillSlug(draft.name)}</code>)}
      </span>
                  <Input
                    aria-label={tr("Skill slash-command name")}
                    className={FIELD}
                    maxLength={64}
                    value={skillName}
                    onChange={(e) => setSkillName(e.target.value)}
                  />
                </label>
              ) : null}
              <label className="grid gap-1 text-sm">
                {tr("Name")}
                <Input
                  className={FIELD}
                  maxLength={120}
                  value={draft.name}
                  onChange={(e) => {
                    const nextName = e.target.value;
                    setDraft({ ...draft, name: nextName });
                    if (targetKind === "prompt") {
                      setSkillName(toSkillSlug(nextName));
                    }
                  }}
                />
              </label>
              <label className="grid gap-1 text-sm">
                {tr("Description")}{" "}
                <span className="text-xs text-[var(--color-text-muted)]">
                  {tr("Optional — helps teammates find it.")}
                </span>
                <Input
                  className={FIELD}
                  maxLength={1024}
                  value={draft.description}
                  onChange={(e) =>
                    setDraft({ ...draft, description: e.target.value })
                  }
                />
              </label>
              <label className="grid gap-1 text-sm">
                {tr("Workflow")}
                <Textarea
                  className={`${FIELD} min-h-80 font-mono text-xs`}
                  value={draft.content}
                  onChange={(e) =>
                    setDraft({ ...draft, content: e.target.value })
                  }
                />
              </label>
              <div className="flex items-center gap-2 text-sm">
                <Checkbox
                  id={shareId}
                  checked={draft.visibility === "workspace"}
                  onCheckedChange={(checked) =>
                    setDraft({
                      ...draft,
                      visibility: checked === true ? "workspace" : "private",
                    })
                  }
                />
                <label htmlFor={shareId} className="cursor-pointer">
                  {tr("Share with this workspace")}
                </label>
              </div>
              {error ? (
                <p className="m-0 text-sm text-[var(--color-status-error-fg)]">
                  {error}
                </p>
              ) : null}
            </div>
          )}
        </div>

        <div className="flex justify-end gap-2 border-t border-[var(--color-border)] px-4 py-3">
          {phase === "saved" ? (
            <Button type="button" variant="default" onClick={onClose}>
              {tr("Done")}
            </Button>
          ) : (
            <>
              <Button
                type="button"
                variant="secondary"
                onClick={onClose}
              >
                {tr("Cancel")}</Button>
              {distillFailed ? null : (
                <Button
                  type="button"
                  variant="default"
                  disabled={
                    phase !== "edit" ||
                    saving ||
                    (targetKind === "skill"
                      ? !toSkillSlug(skillName || draft.name) ||
                        !(draft.description || draft.name).trim()
                      : !draft.name.trim()) ||
                    !draft.content.trim()
                  }
                  onClick={() => void save()}
                >
                  {saving
                    ? tr("Saving…")
                    : targetKind === "skill"
                      ? tr("Save skill")
                      : tr("Save workflow")}
                </Button>
              )}
            </>
          )}
        </div>
      </div>
    </div>,
    document.body,
  );
}

export default SavePromptDialog;
