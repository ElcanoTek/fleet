import { t as tr } from "@/app/lib/i18n";

// principalName renders a principal of the usage report, the adoption report
// or a budget (#2105 QA). An API key id, and the account id a deleted
// account's task spend falls back to, say nothing on their own: the name the
// server sends (a key's name) goes first and the id stays beside it, since
// budgets, the CSV and the API all name the id. A principal that no longer
// exists (the server's principal_deleted) shows this UI's translation of the
// deleted mark, not the server's English label (that one is for the CSV and
// API readers), so a key that happens to be named like a mark is never
// translated as one.
export function principalName(
  id: string,
  kind: "key" | "account",
  label: string | undefined,
  deleted: boolean | undefined,
): string {
  if (deleted) {
    return `${kind === "key" ? tr("(deleted key)") : tr("(deleted account)")} · ${id}`;
  }
  if (label) return `${label} · ${id}`;
  return id;
}
