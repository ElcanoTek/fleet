import {
  gonePrincipalLabel,
  type GonePrincipalState,
  type PrincipalKind,
} from "@/app/lib/i18n/ownedLabels";

// The flags the server sets on a row whose principal nothing has now
// (UsageBucket, AdoptionUser, BudgetStatus).
export type PrincipalFlags = {
  principal_deleted?: boolean;
  principal_missing?: boolean;
};

// gonePrincipal says what is known of a principal nothing has now: it was
// deleted (it existed), or it is missing (nothing says it ever existed, such
// as an address that never had an account). null for any other row.
export function gonePrincipal(flags: PrincipalFlags): GonePrincipalState | null {
  if (flags.principal_deleted) return "deleted";
  if (flags.principal_missing) return "missing";
  return null;
}

// principalName renders a principal of the usage report, the adoption report
// or a budget (#2105 QA). An API key id, and the account id a deleted
// account's task spend falls back to, say nothing on their own: the name the
// server sends (a key's name) goes first and the id stays beside it, since
// budgets, the CSV and the API all name the id. A principal nothing has now
// (gonePrincipal) shows this UI's translation of its mark, not the server's
// English label (that one is for the CSV and API readers), so a key that
// happens to be named like a mark is never translated as one.
export function principalName(
  id: string,
  kind: PrincipalKind,
  label: string | undefined,
  flags: PrincipalFlags,
): string {
  const gone = gonePrincipal(flags);
  if (gone) return `${gonePrincipalLabel(kind, gone)} · ${id}`;
  if (label) return `${label} · ${id}`;
  return id;
}
