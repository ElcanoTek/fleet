// Data types, presets, and normalization helpers for Settings → Admin → Approval alerts.

export type AlertSource = "auto" | "bundle" | "remote";
export type AlertAudience = "actor" | "owner" | "participants" | "once";

export type ApprovalAlertRule = {
  name: string;
  enabled?: boolean;
  enabled_env?: string[];
  server: string;
  source?: AlertSource;
  account?: string;
  tool: string;
  cooldown_seconds?: number;
  stop_on_success?: boolean;
  audience?: AlertAudience;
  args: Record<string, unknown>;
};

export type AvailableAlertServer = {
  name: string;
  display_name?: string;
  source: "bundle" | "remote";
  active: boolean;
  tools?: string[];
};

export type ApprovalAlertsPayload = {
  source: "admin" | "manifest";
  rules: ApprovalAlertRule[];
  manifest_rules: ApprovalAlertRule[];
  env_gates: Record<string, boolean>;
  updated_at?: number;
  updated_by?: string;
  available_servers: AvailableAlertServer[];
};

export type ApprovalAlertTestResult = {
  ok: boolean;
  skipped?: boolean;
  latency_ms: number;
  code: "delivered" | "skipped_inactive" | "env_gate_blocked" | "template_error" | "call_failed";
  detail?: string;
};

export type ArgValueKind = "string" | "boolean" | "number" | "json";

export const TEMPLATE_VARS = [
  "{{.RecipientEmail}}",
  "{{.UserEmail}}",
  "{{.OwnerEmail}}",
  "{{.Participants}}",
  "{{.ConversationTitle}}",
  "{{.ChatURL}}",
  "{{.ToolLabel}}",
  "{{.ToolName}}",
  "{{.ApprovalID}}",
  "{{.ConversationID}}",
  "{{.AppName}}",
] as const;

export function isRuleEnabled(rule: ApprovalAlertRule): boolean {
  return rule.enabled !== false;
}

export function effectiveSource(rule: ApprovalAlertRule): AlertSource {
  if (rule.source === "bundle" || rule.source === "remote" || rule.source === "auto") {
    return rule.source;
  }
  return "auto";
}

export function effectiveAudience(rule: ApprovalAlertRule): AlertAudience {
  if (
    rule.audience === "actor" ||
    rule.audience === "owner" ||
    rule.audience === "participants" ||
    rule.audience === "once"
  ) {
    return rule.audience;
  }
  return "actor";
}

export function effectiveCooldown(rule: ApprovalAlertRule): number {
  return typeof rule.cooldown_seconds === "number" && Number.isFinite(rule.cooldown_seconds)
    ? Math.max(0, Math.floor(rule.cooldown_seconds))
    : 60;
}

export function cloneRules(rules: ApprovalAlertRule[]): ApprovalAlertRule[] {
  return JSON.parse(JSON.stringify(rules)) as ApprovalAlertRule[];
}

export function normalizeRuleForSave(rule: ApprovalAlertRule): ApprovalAlertRule {
  const out: ApprovalAlertRule = {
    name: rule.name.trim(),
    enabled: isRuleEnabled(rule),
    server: rule.server.trim(),
    source: effectiveSource(rule),
    tool: rule.tool.trim(),
    cooldown_seconds: effectiveCooldown(rule),
    stop_on_success: Boolean(rule.stop_on_success),
    audience: effectiveAudience(rule),
    args: rule.args && typeof rule.args === "object" ? rule.args : {},
  };
  const acct = (rule.account ?? "").trim();
  if (acct) out.account = acct;
  const envs = (rule.enabled_env ?? []).map((v) => v.trim()).filter(Boolean);
  if (envs.length > 0) out.enabled_env = envs;
  return out;
}

export function rulesEqual(a: ApprovalAlertRule[], b: ApprovalAlertRule[]): boolean {
  return JSON.stringify(a.map(normalizeRuleForSave)) === JSON.stringify(b.map(normalizeRuleForSave));
}

export function uniqueRuleName(base: string, existing: ApprovalAlertRule[]): string {
  const taken = new Set(existing.map((r) => r.name.trim().toLowerCase()));
  if (!taken.has(base.toLowerCase())) return base;
  let n = 2;
  while (taken.has(`${base}-${n}`.toLowerCase())) {
    n += 1;
  }
  return `${base}-${n}`;
}

export function createEmailPreset(existing: ApprovalAlertRule[]): ApprovalAlertRule {
  return {
    name: uniqueRuleName("email-owner", existing),
    enabled: true,
    server: "ses_outbound",
    source: "bundle",
    tool: "send_email",
    cooldown_seconds: 60,
    stop_on_success: false,
    audience: "participants",
    args: {
      to_email: "{{.RecipientEmail}}",
      subject: "[{{.AppName}}] Action needed: approval waiting",
      content:
        "Action is needed in {{.AppName}} before your conversation can continue.\n\nConversation: {{.ConversationTitle}}\nWaiting for approval: {{.ToolLabel}}\nOpen chat: {{.ChatURL}}",
      content_type: "text/plain",
      private: true,
    },
  };
}

export function createSlackPreset(existing: ApprovalAlertRule[]): ApprovalAlertRule {
  return {
    name: uniqueRuleName("slack-channel", existing),
    enabled: true,
    server: "slack",
    source: "remote",
    tool: "slack_send_message",
    cooldown_seconds: 60,
    stop_on_success: true,
    audience: "once",
    args: {
      channel_id: "",
      message:
        "*Action needed in {{.AppName}}* — {{.UserEmail}} has an approval waiting ({{.ToolLabel}}) in *{{.ConversationTitle}}*.\n<{{.ChatURL}}|Open chat to review>",
    },
  };
}

export function createCustomPreset(existing: ApprovalAlertRule[]): ApprovalAlertRule {
  return {
    name: uniqueRuleName("custom-alert", existing),
    enabled: true,
    server: "",
    source: "auto",
    tool: "",
    cooldown_seconds: 60,
    stop_on_success: false,
    audience: "actor",
    args: {
      message: "Action needed in {{.AppName}}: {{.ToolLabel}} in {{.ConversationTitle}} ({{.ChatURL}})",
    },
  };
}

export function argValueKind(value: unknown): ArgValueKind {
  if (typeof value === "boolean") return "boolean";
  if (typeof value === "number") return "number";
  if (typeof value === "string") return "string";
  return "json";
}

export function defaultValueForKind(kind: ArgValueKind): unknown {
  switch (kind) {
    case "boolean":
      return false;
    case "number":
      return 0;
    case "json":
      return {};
    default:
      return "";
  }
}

export function hasStructuredEditor(tool: string): "email" | "slack" | null {
  const t = tool.trim();
  if (t === "send_email") return "email";
  if (t === "slack_send_message") return "slack";
  return null;
}
