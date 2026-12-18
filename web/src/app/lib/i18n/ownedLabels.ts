import { t } from ".";
import type { BudgetStatus } from "@/app/shared/lib/orchestratorApi";

const MEMORY_KIND: Readonly<Record<string, string>> = {
  fact: t("fact"), preference: t("preference"), identity: t("identity"),
  constraint: t("constraint"), context: t("context"),
};
// A map typed by its enum (`satisfies Record<…>`) makes adding a value to the
// enum without a label here fail the typecheck. At run time a value this build
// does not know (a newer server's) still shows as sent.
const BUDGET_SCOPE = {
  user: t("user"), key: t("key"), project: t("project"),
} satisfies Record<BudgetStatus["scope"], string>;
const BUDGET_WINDOW = {
  day: t("day"), week: t("week"), month: t("month"),
} satisfies Record<BudgetStatus["window"], string>;
const WARNING_SEVERITY: Readonly<Record<string, string>> = {
  warning: t("warning"), error: t("error"), info: t("info"), critical: t("critical"),
};

const MESSAGE_ROLE: Readonly<Record<string, string>> = {
  user: t("user"), assistant: t("assistant"), tool: t("tool"), system: t("system"), developer: t("developer"),
};
// The meters a usage or adoption report names in its `sources`.
const USAGE_SOURCE: Readonly<Record<string, string>> = { tasks: t("tasks"), chat: t("chat"), accounts: t("accounts") };

// The Team Adoption leaderboard's engagement tier and the Budgets table's
// status are worked out in the browser, so their unions live here.
export const ENGAGEMENT_TIERS = ["power", "regular", "light"] as const;
export type EngagementTier = (typeof ENGAGEMENT_TIERS)[number];
const ENGAGEMENT_TIER = {
  power: t("power"), regular: t("regular"), light: t("light\u0004user"),
} satisfies Record<EngagementTier, string>;

export const BUDGET_STATES = ["ok", "alerted", "exhausted"] as const;
export type BudgetState = (typeof BUDGET_STATES)[number];
const BUDGET_STATE = {
  ok: t("ok\u0004budget"), alerted: t("alerted"), exhausted: t("exhausted"),
} satisfies Record<BudgetState, string>;

// A principal (an API key or an account) that nothing has now (#2105 QA):
// "deleted" when it is known to have existed (the server's
// principal_deleted), "missing" when nothing says it ever did
// (principal_missing): an address no account has and no deletion is
// recorded under, a budget's key_id with no sign it ever existed. A row is
// "deleted" only on evidence, so the second kind has its own mark.
export const GONE_PRINCIPAL_STATES = ["deleted", "missing"] as const;
export type GonePrincipalState = (typeof GONE_PRINCIPAL_STATES)[number];
export const PRINCIPAL_KINDS = ["key", "account"] as const;
export type PrincipalKind = (typeof PRINCIPAL_KINDS)[number];
const GONE_PRINCIPAL = {
  key: { deleted: t("(deleted key)"), missing: t("(no such key)") },
  account: { deleted: t("(deleted account)"), missing: t("(no account)") },
} satisfies Record<PrincipalKind, Record<GonePrincipalState, string>>;

function label(labels: Readonly<Record<string, string>>, value: string): string {
  return Object.hasOwn(labels, value) ? labels[value] : value;
}

// Display-only vocabularies: unknown/custom values and API identifiers survive.
export const memoryKindLabel = (value: string): string => label(MEMORY_KIND, value);
export const budgetScopeLabel = (value: string): string => label(BUDGET_SCOPE, value);
export const budgetWindowLabel = (value: string): string => label(BUDGET_WINDOW, value);
export const warningSeverityLabel = (value: string): string => label(WARNING_SEVERITY, value);

export const messageRoleLabel = (value: string): string => label(MESSAGE_ROLE, value);
export const usageSourceLabel = (value: string): string => label(USAGE_SOURCE, value);
export const engagementTierLabel = (tier: EngagementTier): string => ENGAGEMENT_TIER[tier];
export const budgetStateLabel = (state: BudgetState): string => BUDGET_STATE[state];
export const gonePrincipalLabel = (kind: PrincipalKind, state: GonePrincipalState): string => GONE_PRINCIPAL[kind][state];
