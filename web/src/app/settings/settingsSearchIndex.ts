import { t as tr } from "@/app/lib/i18n";

export type SettingsSearchEntry = {
  id: string;
  href: string;
  title: string;
  section: string;
  description: string;
  adminOnly?: boolean;
  keywords: readonly string[];
};

export function getSettingsSearchEntries(isAdmin: boolean, demoMode = false): SettingsSearchEntry[] {
  // Settings → Branding exists only on a Fleet in demo mode.
  const demoEntries: SettingsSearchEntry[] = demoMode
    ? [
        {
          id: "workspace-branding",
          href: "/settings/branding",
          title: tr("Branding"),
          section: tr("Workspace"),
          description: tr("Change this demo's logo, colors, loading spinner and name."),
          keywords: ["branding", "brand", "logo", "colors", "palette", "spinner", "white label", "demo", "app name", "login"],
        },
      ]
    : [];
  const entries: SettingsSearchEntry[] = [
    // ── Workspace & General ────────────────────────────────────────────────
    {
      id: "general-language",
      href: "/settings",
      title: tr("Language"),
      section: tr("General"),
      description: tr("Switch the interface language (English, Spanish, Portuguese)."),
      keywords: ["language", "locale", "english", "spanish", "portuguese", "español", "português", "i18n"],
    },
    {
      id: "general-theme",
      href: "/settings",
      title: tr("Theme"),
      section: tr("General"),
      description: tr("Choose System, Light, or Dark appearance."),
      keywords: ["theme", "dark", "light", "system", "appearance", "color", "mode"],
    },
    {
      id: "general-send-on-enter",
      href: "/settings",
      title: tr("Send on Enter"),
      section: tr("General"),
      description: tr("Choose whether Enter or Ctrl+Enter sends chat messages."),
      keywords: ["enter", "keyboard", "shortcut", "send", "composer", "ctrl+enter", "newline"],
    },
    {
      id: "general-files-beside",
      href: "/settings",
      title: tr("Open files beside the chat"),
      section: tr("General"),
      description: tr("Choose whether clicking a file opens it in the side panel or downloads it."),
      keywords: ["side panel", "preview", "csv", "image", "picture", "download", "split"],
    },
    {
      id: "general-browser-notifications",
      href: "/settings",
      title: tr("Browser notifications"),
      section: tr("General"),
      description: tr("Turn desktop push notifications on or off for this browser."),
      keywords: ["push", "notifications", "desktop", "browser", "bell", "alerts"],
    },
    {
      id: "general-approval-alerts",
      href: "/settings",
      title: tr("Approval alerts (my mute preferences)"),
      section: tr("General"),
      description: tr("Mute all approval alerts or silence specific email or Slack channels for yourself."),
      keywords: ["approval", "alerts", "mute", "silence", "opt out", "slack", "email", "notifications", "quiet"],
    },
    {
      id: "general-email-grants",
      href: "/settings",
      title: tr("Emails sent without asking"),
      section: tr("General"),
      description: tr("See and remove the recipients you chose not to be asked about."),
      keywords: ["email", "approval", "don't ask again", "allowed", "recipients", "domain", "grant", "permission"],
    },
    {
      id: "workspace-team",
      href: "/settings/team",
      title: tr("Team"),
      section: tr("Workspace"),
      description: tr("View your team roster, teammates, and team details."),
      keywords: ["team", "members", "roster", "colleagues", "people", "group"],
    },
    ...demoEntries,

    // ── Model Context & Tools ──────────────────────────────────────────────
    {
      id: "context-connections",
      href: "/settings/connections",
      title: tr("Connections"),
      section: tr("Model Context & Tools"),
      description: tr("Connect and manage MCP servers, OAuth accounts, Slack, email, and shared seats."),
      keywords: ["connections", "mcp", "connectors", "oauth", "slack", "email", "integrations", "accounts", "seats", "plugins"],
    },
    {
      id: "context-skills",
      href: "/settings/skills",
      title: tr("Skills"),
      section: tr("Model Context & Tools"),
      description: tr("Create and manage reusable assistant skills and playbooks."),
      keywords: ["skills", "playbooks", "workflows", "automation", "instructions"],
    },
    {
      id: "context-personas",
      href: "/settings/personas",
      title: tr("Personas"),
      section: tr("Model Context & Tools"),
      description: tr("Customize assistant personas, tone, and default instructions."),
      keywords: ["personas", "persona", "voice", "tone", "system prompt", "instructions", "assistant"],
    },
    {
      id: "context-memories",
      href: "/settings/memories",
      title: tr("Memories"),
      section: tr("Model Context & Tools"),
      description: tr("Review, edit, or delete facts the assistant remembers about your work."),
      keywords: ["memories", "memory", "remember", "facts", "context", "learnings"],
    },
    {
      id: "context-prompts",
      href: "/settings/prompts",
      title: tr("Prompts"),
      section: tr("Model Context & Tools"),
      description: tr("Browse and edit saved prompt templates in the prompt library."),
      keywords: ["prompts", "prompt library", "templates", "snippets", "saved"],
    },
    {
      id: "context-shared-files",
      href: "/settings/shared-files",
      title: tr("Shared files"),
      section: tr("Model Context & Tools"),
      description: tr("Manage workspace-shared reference files and documents."),
      keywords: ["shared files", "files", "documents", "uploads", "attachments", "library"],
    },
  ];

  if (!isAdmin) return entries;

  return [
    ...entries,
    // ── Admin ──────────────────────────────────────────────────────────────
    {
      id: "admin-overview",
      href: "/settings/admin",
      title: tr("Overview"),
      section: tr("Admin"),
      description: tr("Live system health, active chats, sandbox pool, disk usage, and LLM spend."),
      adminOnly: true,
      keywords: ["overview", "health", "stats", "usage", "spend", "credits", "uptime", "sandbox", "disk", "db pool"],
    },
    {
      id: "admin-server",
      href: "/settings/admin/server",
      title: tr("Server & storage"),
      section: tr("Admin"),
      description: tr("Host resource metrics, storage usage, and disk cleanup."),
      adminOnly: true,
      keywords: ["server", "storage", "cleanup", "disk", "memory", "cpu", "host", "database"],
    },
    {
      id: "admin-doctor",
      href: "/settings/admin/doctor",
      title: tr("System checks"),
      section: tr("Admin"),
      description: tr("Run quick or deep host diagnostics (database, sandbox, Caddy, disk)."),
      adminOnly: true,
      keywords: ["doctor", "diagnostics", "system checks", "health check", "podman", "caddy", "subuid"],
    },
    {
      id: "admin-users",
      href: "/settings/admin/users",
      title: tr("Users & roles"),
      section: tr("Admin"),
      description: tr("Manage accounts, admin roles, passwords, background task access, and account deletion."),
      adminOnly: true,
      keywords: ["users", "accounts", "roles", "admin", "passwords", "permissions", "ops_scope", "delete account"],
    },
    {
      id: "admin-chats",
      href: "/settings/admin/chats",
      title: tr("Team chats"),
      section: tr("Admin"),
      description: tr("Inspect team conversations, step in on stuck runs, and review admin notes."),
      adminOnly: true,
      keywords: ["chats", "conversations", "step in", "notes", "archive", "moderation", "patrol"],
    },
    {
      id: "admin-sweep",
      href: "/settings/admin/sweep",
      title: tr("Task sweep"),
      section: tr("Admin"),
      description: tr("Review stale or failing scheduled tasks and dead-letter queues."),
      adminOnly: true,
      keywords: ["sweep", "tasks", "scheduled", "stale", "dlq", "cleanup", "jobs"],
    },
    {
      id: "admin-features",
      href: "/settings/admin/features",
      title: tr("Features & workspace settings"),
      section: tr("Admin"),
      description: tr("Live feature toggles, model tiers, limits, and workspace overrides."),
      adminOnly: true,
      keywords: ["features", "settings", "flags", "workspace settings", "overrides", "limits"],
    },
    {
      id: "admin-features-pii",
      href: "/settings/admin/features",
      title: tr("PII redaction"),
      section: tr("Admin · Features"),
      description: tr("Configure PII detection, redaction, or blocking on tool outputs."),
      adminOnly: true,
      keywords: ["pii", "redaction", "privacy", "ssn", "credit card", "phone", "security"],
    },
    {
      id: "admin-features-guardrail",
      href: "/settings/admin/features",
      title: tr("Prompt-injection guardrail"),
      section: tr("Admin · Features"),
      description: tr("Configure and probe the prompt-injection detector URL and mode."),
      adminOnly: true,
      keywords: ["guardrail", "injection", "prompt injection", "detector", "security", "probe"],
    },
    {
      id: "admin-features-models",
      href: "/settings/admin/features",
      title: tr("Default & fallback models"),
      section: tr("Admin · Features"),
      description: tr("Change workspace default, advanced, and task model tiers and roll out updates."),
      adminOnly: true,
      keywords: ["models", "default model", "fallback model", "advanced model", "task model", "rollout", "tier"],
    },
    {
      id: "admin-features-tools",
      href: "/settings/admin/features",
      title: tr("Tool disclosure & output ceiling"),
      section: tr("Admin · Features"),
      description: tr("Adjust tool disclosure threshold and maximum tool output bytes."),
      adminOnly: true,
      keywords: ["tool disclosure", "tool output", "threshold", "bytes", "ceiling", "context"],
    },
    {
      id: "admin-alerts",
      href: "/settings/admin/alerts",
      title: tr("Approval alerts (workspace rules)"),
      section: tr("Admin"),
      description: tr("Configure, reorder, test, or disable Slack, email, and custom MCP approval alert rules live."),
      adminOnly: true,
      keywords: ["approval alerts", "alerts", "slack", "email", "ses_outbound", "mcp", "cooldown", "fallback", "audience", "manifest", "test"],
    },
    {
      id: "admin-sidebar",
      href: "/settings/admin/sidebar",
      title: tr("Workspace default sidebar"),
      section: tr("Admin"),
      description: tr("Customize the default left navigation rail everyone starts with."),
      adminOnly: true,
      keywords: ["sidebar", "navigation", "rail", "pins", "default layout", "menu"],
    },
    {
      id: "admin-providers",
      href: "/settings/admin/providers",
      title: tr("LLM providers & API keys"),
      section: tr("Admin"),
      description: tr("Add, edit, and test OpenRouter, OpenAI, Anthropic, and custom LLM providers."),
      adminOnly: true,
      keywords: ["providers", "llm", "api key", "openrouter", "openai", "anthropic", "gemini", "models", "credentials"],
    },
  ];
}

export function searchSettingsEntries(
  entries: SettingsSearchEntry[],
  rawQuery: string,
): SettingsSearchEntry[] {
  const query = rawQuery.trim().toLowerCase();
  if (!query) return [];
  const tokens = query.split(/\s+/).filter(Boolean);

  const scored: Array<{ entry: SettingsSearchEntry; score: number }> = [];
  for (const entry of entries) {
    const title = entry.title.toLowerCase();
    const section = entry.section.toLowerCase();
    const desc = entry.description.toLowerCase();
    const keywords = entry.keywords.join(" ").toLowerCase();
    const haystack = `${title} ${section} ${desc} ${keywords}`;

    if (!tokens.every((tok) => haystack.includes(tok))) {
      continue;
    }

    let score = 0;
    if (title === query) score += 100;
    else if (title.startsWith(query)) score += 70;
    else if (title.includes(query)) score += 50;

    for (const tok of tokens) {
      if (title.includes(tok)) score += 20;
      else if (section.includes(tok)) score += 12;
      else if (keywords.includes(tok)) score += 8;
      else if (desc.includes(tok)) score += 4;
    }

    scored.push({ entry, score });
  }

  scored.sort((a, b) => b.score - a.score || a.entry.title.localeCompare(b.entry.title));
  return scored.slice(0, 12).map((s) => s.entry);
}
