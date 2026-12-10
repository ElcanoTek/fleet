import { rich } from "@/app/lib/i18n/rich";
import { t as tr } from "@/app/lib/i18n";
import { useEffect, useMemo, useState } from "react";
import { usePageMemoryObject } from "@/app/shared/hooks/usePageMemory";
import { FormFields } from "./FormFields";
import { Icon } from "./Icon";
import {
  formInitialValues,
  isPillReady,
  pillToPrompt,
  type PillField,
  type PillFieldValue,
  type PillFormShape,
  type PillValues,
} from "@/app/chat/ui/protocolPills";
import type { PromptLibraryItem } from "@/app/shared/lib/orchestratorApi";
import { paletteColors, rememberPickerValues, splitRecipients } from "@/app/shared/lib/formPickers";
import { isValidEmail } from "@/app/shared/lib/format";

// A Prompt Library FORM prompt: a Git YAML prompt that declares `fields` and a
// `promptTemplate` (docs/PROMPT-LIBRARY.md, "Form prompts"). Selecting one in
// the picker shows this form where a plain entry shows its text, so nobody has
// to hunt for `[PLACEHOLDERS]` inside an inserted prompt and overwrite each
// one by hand — the failure that motivated forms in the first place.
//
// What it deliberately does NOT do is send anything. "Use prompt" renders the
// template and hands the text to the same onInsert a plain entry uses, so it
// lands in the chat composer or the task's prompt exactly where a plain entry
// would, and the user can still read it, edit it and attach files before
// anything runs. The form is a faster way to write the draft, not a new way to
// start work.
//
// The fields are drawn by FormFields, the components the chat empty-state
// cards use, and rendered by the cards' pillToPrompt with one extra rule
// (dropBlankLines): a template line whose tokens were all left blank is
// dropped, so an unanswered optional field vanishes instead of leaving
// "Deals: {deals}" in the prompt. The cards do not pass that option, so their
// output is unchanged.
//
// A form shown in a list that opens one entry at a time (Settings → Prompts,
// the pickers) unmounts when another entry is opened. Given `keepAs`, its
// answers are kept in page memory under that name, so opening the entry
// again finds them (docs/WEB-UI-RULES.md, "Tabs"); the caller's
// PageMemoryProvider decides how long: the page, or the open picker.

/** A library entry carrying a usable form. The server only sends `fields`
 *  and `prompt_template` for a form that validated, but the picker checks
 *  both anyway so a partial payload falls back to the plain behaviour. */
export type FormPromptItem = PromptLibraryItem & {
  fields: PillField[];
  prompt_template: string;
};

export function isFormPrompt(p: PromptLibraryItem): p is FormPromptItem {
  return (
    Array.isArray(p.fields) &&
    p.fields.length > 0 &&
    typeof p.prompt_template === "string" &&
    p.prompt_template.trim() !== ""
  );
}

/** Starting values for a library form. The same as a card's, with one
 *  difference: a number field with no `default` starts BLANK rather than at
 *  its `min` (or 0). On a card that 0 is harmless, but here an untouched
 *  optional number would put "Budget: 0" into the prompt instead of letting
 *  its line drop like any other unanswered optional field. A required number
 *  with no default therefore has to be typed, which is the point of
 *  `required`. */
export function libraryFormInitialValues(shape: PillFormShape): PillValues {
  const values = formInitialValues(shape);
  for (const f of shape.fields ?? []) {
    if (f.type === "number" && f.default === undefined) values[f.key] = "";
  }
  return values;
}

/** Whether an answer kept from an earlier look at the prompt still fits the
 *  field as the prompt has it now (its owner can save a new version
 *  meanwhile, and a field can change its kind under the same key): a value
 *  the field's control could have given. A number is a number or blank; a
 *  choice is one the field still offers (blank only where it offers none);
 *  recipients are addresses. An answer that does not fit is not used: the
 *  field starts from its default, so the preview and Use prompt never carry
 *  a value the form cannot show. */
export function keptAnswerFits(field: PillField | undefined, value: PillFieldValue): boolean {
  if (!field) return false;
  switch (field.type) {
    case "toggle":
      return typeof value === "boolean";
    case "number":
      return value === "" || (typeof value === "number" && Number.isFinite(value));
    case "daterange":
      return typeof value === "object" && value !== null && typeof value.from === "string" && typeof value.to === "string";
    case "select":
      return typeof value === "string" && (value === "" ? (field.options ?? []).length === 0 : (field.options ?? []).includes(value));
    case "palette":
      return typeof value === "string" && (value === "" ? (field.options ?? []).length === 0 : paletteColors(field, value) !== null);
    case "recipients":
      return typeof value === "string" && splitRecipients(value).every(isValidEmail);
    default:
      return typeof value === "string";
  }
}

export function PromptLibraryForm({
  prompt,
  note,
  onUse,
  onValuesChange,
  keepAs,
}: {
  prompt: FormPromptItem;
  /** Provenance line shown beside the actions ("Tracked in prompts/…"). */
  note: string;
  /** Receives the text to insert: the rendered prompt, or the raw template. */
  onUse: (text: string) => void;
  /** Told the form's values as they change (and once on open), for a caller
   *  that shows their effect somewhere, as the email templates' example does. */
  onValuesChange?: (values: PillValues) => void;
  /** Keep the answers in page memory under this name (the entry's id), for
   *  a list whose entries take turns being open. */
  keepAs?: string;
}) {
  const shape: PillFormShape = {
    title: prompt.name,
    fields: prompt.fields,
    promptTemplate: prompt.prompt_template,
  };
  const [start] = useState<PillValues>(() => libraryFormInitialValues(shape));
  const [local, setLocal] = useState<PillValues>(start);
  const [kept, setKept] = usePageMemoryObject<PillValues>(`prompt-form.${keepAs ?? ""}`);
  // Kept answers over the form's own defaults: a field the prompt has
  // gained since (its owner saved a new version) starts from its default,
  // and so does one whose kept answer no longer fits it.
  const fields = prompt.fields;
  const values = useMemo(() => {
    if (!keepAs) return local;
    if (!kept) return start;
    const out: PillValues = { ...start };
    for (const [key, value] of Object.entries(kept)) {
      if (keptAnswerFits(fields?.find((f) => f.key === key), value)) out[key] = value;
    }
    return out;
  }, [keepAs, kept, start, local, fields]);
  const set = (key: string, value: PillFieldValue) => {
    // Only the answers given are kept; the rest come from the defaults, the
    // current version's included, when they are read (above).
    if (keepAs) setKept((prev) => ({ ...prev, [key]: value }));
    else setLocal((prev) => ({ ...prev, [key]: value }));
  };
  useEffect(() => {
    onValuesChange?.(values);
  }, [values, onValuesChange]);

  const rendered = pillToPrompt(shape, values, { dropBlankLines: true });
  const requiredFilled = isPillReady(shape, values);
  // A template made only of optional-token lines renders to nothing until one
  // of them is answered; say so, since no field carries a * to explain why
  // Use prompt is unavailable.
  const empty = rendered.trim() === "";
  const ready = requiredFilled && !empty;

  return (
    <section
      aria-label={tr("{0} form", [prompt.name])}
      className="mt-3 flex min-h-0 flex-1 flex-col gap-3"
    >
      <p className="m-0 text-xs text-[var(--color-text-muted)]">
        {rich("Fill in the form, then {0} puts the finished prompt in your draft to review before you send it. Fields marked {1} are required.", <strong>{tr("Use prompt")}</strong>, <span className="text-[var(--color-accent)]">*</span>)}
      </p>
      <div className="grid gap-3">
        <FormFields
          fields={prompt.fields}
          values={values}
          onChange={set}
          advancedLabel={tr("More options")}
        />
      </div>
      <div className="flex min-h-0 flex-1 flex-col gap-1">
        <span className="text-[0.66rem] font-semibold uppercase tracking-[0.1em] text-[var(--color-text-muted)]">
          {tr("Prompt preview")}
        </span>
        <pre
          data-testid="prompt-form-preview"
          className="m-0 min-h-24 flex-1 overflow-auto whitespace-pre-wrap rounded-lg border border-[var(--color-border)] bg-[var(--color-surface-2)] p-3 text-xs text-[var(--color-text-secondary)]"
        >
          {rendered}
        </pre>
      </div>
      <div className="flex flex-wrap items-center justify-between gap-3">
        <span className="text-xs text-[var(--color-text-muted)]">
          {requiredFilled && empty ? tr("Fill in at least one field to use this prompt.") : note}
        </span>
        <div className="flex flex-wrap items-center gap-2">
          <button
            type="button"
            className="btn btn-secondary"
            // The template with its {tokens} intact, for someone who would
            // rather fill it in by hand in the draft.
            onClick={() => onUse(prompt.prompt_template)}
          >
            {tr("Insert raw prompt")}
          </button>
          <button
            type="button"
            className="btn btn-primary"
            disabled={!ready}
            onClick={() => {
              if (!ready) return;
              // So the next form offers these recipients and this style again.
              rememberPickerValues(prompt.fields, values);
              onUse(rendered);
            }}
          >
            <Icon name="arrow-up" className="mr-1.5 size-3.5 rotate-90" />
            {tr("Use prompt")}
          </button>
        </div>
      </div>
    </section>
  );
}
