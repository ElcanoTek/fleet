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
  power: t("power"), regular: t("regular"), light: t("light"),
} satisfies Record<EngagementTier, string>;

export const BUDGET_STATES = ["ok", "alerted", "exhausted"] as const;
export type BudgetState = (typeof BUDGET_STATES)[number];
const BUDGET_STATE = {
  ok: t("ok"), alerted: t("alerted"), exhausted: t("exhausted"),
} satisfies Record<BudgetState, string>;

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
