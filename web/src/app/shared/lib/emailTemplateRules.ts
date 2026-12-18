import { t as tr, tCount } from "@/app/lib/i18n";
import type { EmailTemplateSection } from "@/app/shared/lib/orchestratorApi";

// How the Email templates library words a template's enforced limits
// (docs/EMAIL-TEMPLATES.md). The limit names are the bundle's; a name this
// build does not know is left out rather than shown raw, so a newer bundle
// never puts "max_something: 3" in front of a person.

const BLOCK_LABELS: Record<string, () => string> = {
  text: () => tr("Text"),
  headline_metrics: () => tr("Number cards"),
  metrics: () => tr("Key figures"),
  callout: () => tr("Callout box"),
  table: () => tr("Table"),
  chart: () => tr("Chart"),
  cta: () => tr("Button"),
  closing: () => tr("Sign-off"),
};

/** The reader's name for a mail block type; the raw type when unknown. */
export function blockLabel(block: string): string {
  return BLOCK_LABELS[block]?.() ?? block;
}

/** A section's limits as short phrases, in a fixed reading order. */
export function limitPhrases(limits: EmailTemplateSection["limits"]): string[] {
  const l = limits ?? {};
  const has = (key: string) => typeof l[key] === "number";
  const out: string[] = [];

  // A bundle sets these limits, so any of them can be 1: each picks its
  // message by count, and the noun agrees ("Hasta 1 palabra").
  if (has("max_words")) out.push(tCount(l.max_words, "Up to 1 word", "Up to {0} words"));

  if (l.max_paragraphs === 0) out.push(tr("No paragraphs"));
  else if (has("max_paragraphs")) out.push(tCount(l.max_paragraphs, "One paragraph", "Up to {0} paragraphs"));

  if (l.max_bullets === 0) out.push(tr("No bullets"));
  else if (has("min_bullets") && l.min_bullets === l.max_bullets) out.push(tCount(l.max_bullets, "Exactly 1 bullet", "Exactly {0} bullets"));
  // never-one: a range of two counts takes the plural ("de 1 a 3 viñetas").
  else if (has("min_bullets") && has("max_bullets")) out.push(tr("{0} to {1} bullets", [l.min_bullets, l.max_bullets]));
  else if (has("max_bullets")) out.push(tCount(l.max_bullets, "Up to 1 bullet", "Up to {0} bullets"));
  else if (has("min_bullets")) out.push(tCount(l.min_bullets, "At least 1 bullet", "At least {0} bullets"));
  if (has("max_words_per_bullet")) out.push(tCount(l.max_words_per_bullet, "1 word per bullet at most", "{0} words per bullet at most"));

  if (has("min_items") && l.min_items === l.max_items) out.push(tCount(l.max_items, "Exactly 1 number", "Exactly {0} numbers"));
  // never-one: a range of two counts takes the plural.
  else if (has("min_items") && has("max_items")) out.push(tr("{0} to {1} numbers", [l.min_items, l.max_items]));
  else if (has("max_items")) out.push(tCount(l.max_items, "Up to 1 number", "Up to {0} numbers"));
  else if (has("min_items")) out.push(tCount(l.min_items, "At least 1 number", "At least {0} numbers"));

  if (has("max_rows")) out.push(tCount(l.max_rows, "Up to 1 row", "Up to {0} rows"));
  if (has("max_columns")) out.push(tCount(l.max_columns, "Up to 1 column", "Up to {0} columns"));
  return out;
}

/** A never-say entry as shown: a `re:` pattern is described, not printed. */
export function neverSayLabel(entry: string): string | null {
  return entry.trim().startsWith("re:") ? null : entry.trim();
}
