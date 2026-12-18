import { formatNumber, t as tr } from "@/app/lib/i18n";
import { rich } from "@/app/lib/i18n/rich";
import type { ReactNode } from "react";
// Pure helpers for the connector directory on the connections page (#538 +
// the directory expansion): category labels/ordering, search filtering, and
// provenance/auth presentation. Kept out of the page component so vitest can
// cover the logic without rendering.

import type { StatusTone } from "@/app/shared/ui/StatusChip";

export type CatalogThirdParty = {
  name: string;
  display_name: string;
  description: string;
  url: string;
  vendor?: string;
  docs_url?: string;
  repo_url?: string;
  category?: string;
  tags?: string[];
  // Hosting-operator trust tier — who runs the endpoint (distinct from the
  // bundled/third_party CLASS): "official" (the service's own vendor),
  // "third_party" (an aggregator/integrator hosting access to other vendors'
  // services), "community" (an identifiable maintainer who is neither).
  provenance: string;
  auth?: string;
  // Onboarding guidance (connector-directory onboarding): a visible sentence
  // on where the URL/key comes from, the vendor's connect walkthrough URL,
  // and — for api_key entries — the header name the key is sent under.
  setup_hint?: string;
  setup_url?: string;
  api_key_header?: string;
  api_key_query?: string;
  // The scheme fleet sends in front of the key under api_key_header ("Token
  // token="); shown beside the key field so the user pastes only the key.
  api_key_prefix?: string;
  // Alternative endpoints for the same server (a vendor's regional hosts),
  // offered as a select on the card; the chosen URL is what the add posts.
  url_variants?: { id: string; label: string; url: string }[];
  // "manual" = the vendor's authorization server has no dynamic client
  // registration; the guided form collects a bring-your-own OAuth client ID
  // (+ optional secret) up front.
  client_registration?: string;
  // "required" = the vendor's authorization server accepts no public clients,
  // so a manual client ID is useless without its secret; the guided form makes
  // the secret field mandatory instead of "optional" (GitHub, #1006).
  client_secret?: string;
  // Preferred fallback for the popular picks when a workspace omits a default pick.
  featured?: boolean;
};

export type CatalogBundled = {
  name: string;
  display_name?: string;
  description: string;
  tool_count: number;
  beta?: boolean;
  // Credential-account seat names (never secret values) provisioned for this
  // connector; the availability UI offers them as the user's default seat.
  accounts?: string[];
  enabled_by_default?: boolean;
  // Manifest-declared external data this connector touches
  // ("s3://bucket", "jmap://host"). Display-only inventory; the credential's
  // scope remains the authority on what is actually reachable.
  data_sources?: string[];
  // false = an always-on connector: wired into every turn by the operator,
  // rendered as a visible-but-locked row (no per-user toggle).
  optional?: boolean;
  // Tools-picker category ID ("ssps", "deal-management", …).
  category?: string;
  // Declared by the workspace but its credentials are not set on this
  // deployment: it never started, so the card has no toggles. The chat
  // Tools library's "Set up in Settings" link lands here.
  needs_setup?: boolean;
};

// A user's explicit availability choice for one connector (absence = operator
// default). Mirrors the Go store.ConnectorPref wire shape.
export type ConnectorPref = {
  kind: "bundled" | "remote";
  connector_id: string;
  enabled: boolean;
  // Bundled only: start this connector ON in new conversations. Meaningful
  // only while enabled; writers always send the complete row.
  auto_enable?: boolean;
  default_account?: string;
};

// prefFor looks up an explicit pref; effectiveEnabled collapses the tri-state
// for display: explicit choice wins, otherwise a connector is available.
export function prefFor(
  prefs: ConnectorPref[],
  kind: "bundled" | "remote",
  id: string,
): ConnectorPref | undefined {
  return prefs.find((p) => p.kind === kind && p.connector_id === id);
}

export function effectiveEnabled(
  prefs: ConnectorPref[],
  kind: "bundled" | "remote",
  id: string,
): boolean {
  return prefFor(prefs, kind, id)?.enabled ?? true;
}

export type MS365Config = {
  configured: boolean;
  source: "env" | "db" | "none";
  client_id?: string;
  tenant_id?: string;
  authorize_redirect_uri: string;
  mcp_url?: string;
  can_edit?: boolean;
};

export const MS365_GRAPH_DELEGATED_PERMISSIONS = [
  "User.Read",
  "Mail.ReadWrite",
  "Mail.Send",
  "Calendars.ReadWrite",
  "Files.ReadWrite",
  "Chat.ReadWrite",
  "Chat.Create",
  "ChannelMessage.Read.All",
  "ChannelMessage.Send",
  "Team.ReadBasic.All",
  "TeamMember.Read.All",
  "Sites.Read.All",
  "Tasks.ReadWrite",
  "Contacts.Read",
  "People.Read",
] as const;

export type CatalogResponse = {
  bundled: CatalogBundled[];
  third_party: CatalogThirdParty[];
  remote_mcp_enabled: boolean;
  // The OAuth callback URL manual client registrations must use; shown in the
  // guided add form so "the callback URL shown in your Fleet instance" exists.
  oauth_redirect_uri?: string;
  ms365_config?: MS365Config;
};

// Display names for the curated category slugs the built-in directory uses.
// An unknown slug (a bundle can invent its own) falls back to title-case, so
// nothing breaks when a bundle adds e.g. `ad-tech`.
const CATEGORY_LABELS: Record<string, string> = {
  development: tr("Developer Tools"),
  "cloud-infrastructure": tr("Cloud & Infrastructure"),
  databases: tr("Databases"),
  "data-analytics": tr("Data & Analytics"),
  "web-search": tr("Web Search & Scraping"),
  productivity: tr("Productivity & Projects"),
  communication: tr("Communication & Meetings"),
  "crm-sales": tr("CRM & Sales"),
  "customer-support": tr("Customer Support"),
  "commerce-payments": tr("Commerce & Payments"),
  finance: tr("Finance"),
  "design-media": tr("Design & Media"),
  observability: tr("Observability"),
  security: tr("Security"),
  "ai-ml": tr("AI & ML"),
  automation: tr("Automation & Integrations"),
  "marketing-social": tr("Marketing & Social"),
  "knowledge-docs": tr("Docs & Knowledge"),
  "travel-local": tr("Travel & Local"),
  other: tr("Other"),
};

// Icon (core-icons sprite symbol id) for each curated category slug, shown
// on the directory's category chips and entry cards. An unknown slug (a
// bundle can invent its own) falls back to the generic connector plug.
const CATEGORY_ICONS: Record<string, string> = {
  development: "tools",
  "cloud-infrastructure": "cloud",
  databases: "database",
  "data-analytics": "bar-chart",
  "web-search": "search",
  productivity: "check-square",
  communication: "message",
  "crm-sales": "briefcase",
  "customer-support": "headphones",
  "commerce-payments": "shopping-cart",
  finance: "dollar-sign",
  "design-media": "image",
  observability: "activity",
  security: "shield",
  "ai-ml": "sparkles",
  automation: "zap",
  "marketing-social": "megaphone",
  "knowledge-docs": "book",
  "travel-local": "map-pin",
  other: "plug",
};

export function categoryIcon(slug: string): string {
  return CATEGORY_ICONS[slug || "other"] ?? "plug";
}

// Directory section order — curated slugs in a deliberate reading order,
// unknown categories appended alphabetically, "other" always last.
const CATEGORY_ORDER = Object.keys(CATEGORY_LABELS);

export function categoryLabel(slug: string): string {
  const s = slug || "other";
  const known = CATEGORY_LABELS[s];
  if (known) return known;
  return s
    .split("-")
    .map((w) => (w ? w[0].toUpperCase() + w.slice(1) : w))
    .join(" ");
}

// categoriesOf returns the distinct categories present, in directory order,
// with counts — the source for the filter chips.
export function categoriesOf(
  entries: CatalogThirdParty[],
): { slug: string; label: string; count: number }[] {
  const counts = new Map<string, number>();
  for (const e of entries) {
    const slug = e.category || "other";
    counts.set(slug, (counts.get(slug) ?? 0) + 1);
  }
  const known = CATEGORY_ORDER.filter((s) => counts.has(s));
  const unknown = [...counts.keys()]
    .filter((s) => !CATEGORY_ORDER.includes(s))
    .sort();
  return [
    ...known.filter((s) => s !== "other"),
    ...unknown,
    ...(counts.has("other") ? ["other"] : []),
  ].map((slug) => ({
    slug,
    label: categoryLabel(slug),
    count: counts.get(slug) ?? 0,
  }));
}

// FEATURED_SLUG is the reserved pseudo-category slug for the ✦ Featured
// chip: it selects entries flagged `featured` across all real categories.
export const FEATURED_SLUG = "featured";

// filterCatalog narrows by a category slug ("" = all, FEATURED_SLUG =
// featured entries across categories) and a free-text query
// matched case-insensitively against name, display name, description, vendor,
// category, and tags.
export function filterCatalog(
  entries: CatalogThirdParty[],
  query: string,
  category: string,
): CatalogThirdParty[] {
  const q = query.trim().toLowerCase();
  return entries.filter((e) => {
    if (category === FEATURED_SLUG) {
      if (!e.featured) return false;
    } else if (category && (e.category || "other") !== category) return false;
    if (!q) return true;
    return (
      e.display_name.toLowerCase().includes(q) ||
      e.name.includes(q) ||
      e.description.toLowerCase().includes(q) ||
      (e.vendor ?? "").toLowerCase().includes(q) ||
      categoryLabel(e.category || "other")
        .toLowerCase()
        .includes(q) ||
      (e.tags ?? []).some((t) => t.includes(q))
    );
  });
}

// groupByCategory splits a (filtered) list into ordered sections.
export function groupByCategory(
  entries: CatalogThirdParty[],
): { slug: string; label: string; entries: CatalogThirdParty[] }[] {
  return categoriesOf(entries).map(({ slug, label }) => ({
    slug,
    label,
    entries: entries.filter((e) => (e.category || "other") === slug),
  }));
}

// provenanceBadge maps the hosting-operator trust tier to its chip. Official
// = the vendor itself operates the endpoint; Aggregator = an identifiable
// platform hosting access to OTHER vendors' services (it sees the traffic and
// often holds the delegated tokens); Community = an identifiable maintainer
// who is neither. Anything unexpected renders as Community — never inflate
// trust on bad input.
export function provenanceBadge(provenance: string): {
  label: string;
  tone: StatusTone;
} {
  switch (provenance) {
    case "official":
      return { label: tr("Official"), tone: "success" };
    case "third_party":
      return { label: tr("Aggregator"), tone: "warning" };
    default:
      return { label: tr("Community"), tone: "warning" };
  }
}

// needsTenantURL — a {placeholder} endpoint is per org/workspace/store and
// can't be one-click added; the user supplies the placeholder values through
// the card's guided form.
export function needsTenantURL(e: CatalogThirdParty): boolean {
  return e.url.includes("{");
}

// placeholdersOf extracts the {placeholder} tokens from a tenant-scoped URL
// template, deduped, in order of appearance — one guided-form input each.
export function placeholdersOf(url: string): string[] {
  const out: string[] = [];
  for (const m of url.matchAll(/\{([^{}]+)\}/g)) {
    if (!out.includes(m[1])) out.push(m[1]);
  }
  return out;
}

// placeholderIsSecret: a {placeholder} named like a credential
// ({api_token}, {api-key}, {client_secret}, {password}, {pat}). Some vendors take
// the key in the URL itself; the guided form does not keep such a value
// past the card that showed it (DirectoryCard), as it does not keep the
// API key.
export function placeholderIsSecret(ph: string): boolean {
  if (/token|key|secret|passw(or)?d|credential|passphrase|passcode|authorization|session ?id/i.test(ph)) return true;
  return ph
    .replace(/([a-z0-9])([A-Z])/g, "$1 $2")
    .replace(/([A-Z]+)([A-Z][a-z])/g, "$1 $2")
    .toLowerCase()
    .split(/[^a-z0-9]+/)
    .some((word) => SECRET_WORDS.has(word));
}

// Whole words of a placeholder name that mark it a credential too
// ({pat}, {auth}, {pwd}, {jwt}, {XMLAuth}, {auth.pat}, …), where a substring
// test would also catch {server_path} or {author}. A word that only names
// where a credential goes ({auth_host}, {session-name}) is taken as one too:
// such a value is typed again rather than kept.
const SECRET_WORDS = new Set([
  "pat", "pw", "pwd", "pass", "auth", "oauth", "authcode", "basicauth", "bearer", "jwt", "otp", "hmac", "sas",
  "sig", "signature", "cookie", "session", "sid", "sessid", "cred", "creds",
]);

// placeholderLabel humanizes a {placeholder} token for the guided form:
// "tenantId" / "tenant_id" / "tenant-id" all render "tenant id".
export function placeholderLabel(ph: string): string {
  return ph
    .replace(/([a-z0-9])([A-Z])/g, "$1 $2")
    .replace(/[-_]+/g, " ")
    .toLowerCase()
    .trim();
}

// fillPlaceholders substitutes the user's values into the URL template. Values
// are trimmed; slashes are allowed (some templates take a host or a path
// segment) but whitespace and braces are not — the preview + backend URL
// validation catch the rest.
export function fillPlaceholders(
  url: string,
  values: Record<string, string>,
): string {
  return url.replace(/\{([^{}]+)\}/g, (whole, ph: string) => {
    const v = (values[ph] ?? "").trim();
    return v === "" ? whole : v;
  });
}

// placeholderValueOK — a single placeholder value is usable when present and
// free of characters that would corrupt the URL.
export function placeholderValueOK(v: string): boolean {
  const t = v.trim();
  return t !== "" && !/[\s{}]/.test(t);
}

// operatorSentence is the consent step's sentence about who runs an
// endpoint, chosen by the entry's provenance (never by its translated badge
// label, which reads "Agregador" in Spanish): an aggregator hosts access to
// other vendors' services; any other operator is neither the vendor nor the
// workspace.
export function operatorSentence(provenance: string, operator: ReactNode): ReactNode {
  return provenance === "third_party"
    ? rich("This endpoint is operated by {0} — a platform that hosts access to other vendors' services, not the services themselves.", operator)
    : rich("This endpoint is operated by {0} — not the vendor of the underlying service, and not your workspace.", operator);
}

// probeNote is what the add-time probe found, as a sentence of its own after
// a success notice ("Gmail connected. 12 tools available; key verified."),
// or "" when it found nothing to say. Each combination is one message, so
// Spanish and Portuguese write its clauses and its count their own way.
//
// The observed tool count is decorative, never blocking: an absent or zero
// count says nothing. The key is worded honestly. The add-time probe counts
// a key as verified only when the vendor answered a deliberately invalid key
// differently from the real one (at the handshake or at one read-only tool
// call). When it did not — the vendor validates arguments before it
// authenticates, the tool needs no key, the key is not allowed that tool, or
// the control probe simply got no answer — nothing was proven, and the note
// says so without guessing at the cause: the key is checked on the user's
// first real call. Undefined (an open or OAuth add) says nothing of the key.
export function probeNote(count: number | undefined, verified: boolean | undefined): string {
  const tools = count && count > 0 ? count : 0;
  if (verified === undefined) {
    if (!tools) return "";
    return tools === 1 ? tr("1 tool available.") : tr("{0} tools available.", [formatNumber(tools)]);
  }
  if (verified) {
    if (!tools) return tr("Key verified.");
    return tools === 1 ? tr("1 tool available; key verified.") : tr("{0} tools available; key verified.", [formatNumber(tools)]);
  }
  if (!tools) return tr("The key could not be verified now — it is checked on your first call.");
  return tools === 1
    ? tr("1 tool available; the key could not be verified now — it is checked on your first call.")
    : tr("{0} tools available; the key could not be verified now — it is checked on your first call.", [formatNumber(tools)]);
}

// withProbeNote puts probeNote's sentence, if any, after a whole notice.
export function withProbeNote(notice: string, count: number | undefined, verified: boolean | undefined): string {
  const note = probeNote(count, verified);
  return note ? `${notice} ${note}` : notice;
}

// setupLink is the best "how do I connect this?" destination: the explicit
// setup walkthrough when the entry has one, else the vendor docs.
export function setupLink(e: CatalogThirdParty): string | null {
  return e.setup_url || e.docs_url || null;
}

// authHint is the small secondary label describing what connecting takes.
// OAuth is the default expectation and renders no hint.
export function authHint(e: CatalogThirdParty): string | null {
  if (needsTenantURL(e)) return tr("Needs your URL");
  switch (e.auth) {
    case "open":
      return tr("No sign-in needed");
    case "api_key":
      return tr("Needs an API key");
    default:
      return null;
  }
}

// consentRequired — adding a server whose endpoint is NOT operated by the
// service's own vendor gets an explicit, operator-named consent step: that
// operator receives tool-call arguments (which can include conversation
// content) and, for OAuth flows, often holds the delegated access token.
export function consentRequired(e: CatalogThirdParty): boolean {
  return e.provenance !== "official";
}

// effectiveAutoEnable collapses the new-chat seeding state for display:
// explicit choice wins (and requires availability), otherwise the operator's
// enabled_by_default.
export function effectiveAutoEnable(
  prefs: ConnectorPref[],
  id: string,
  operatorDefault: boolean | undefined,
): boolean {
  const p = prefFor(prefs, "bundled", id);
  if (p) return p.enabled && (p.auto_enable ?? false);
  return operatorDefault ?? false;
}

// connectorParamOf parses the ?connector=<name> deep link (from docs, the
// browserbase skill's "add it under Settings → Connections" fallback, or
// anywhere else that wants to land a user one paste away from connecting a
// specific directory entry). The value is a catalog entry NAME — trimmed and
// lowercased to match the directory's canonical lowercase names — never a URL.
export function connectorParamOf(search: string): string | null {
  const raw = new URLSearchParams(search).get("connector");
  const name = (raw ?? "").trim().toLowerCase();
  return name === "" ? null : name;
}

// connectorBuilderMessage composes the guided chat draft that preloads the
// built-in `/connector-builder` skill when a user clicks "Create your own
// connection" in Settings → Connections.
export function connectorBuilderMessage(opts?: {
  target?: string;
  goal?: string;
  shareScope?: "personal" | "everyone";
}): string {
  const target = (opts?.target ?? "").trim();
  const goal = (opts?.goal ?? "").trim();
  const scope =
    opts?.shareScope === "everyone"
      ? tr("everyone on this Fleet box (share_scope='everyone')")
      : tr("just for me (share_scope='personal')");
  const lines = [
    tr("/connector-builder Help me build and configure a connection in Fleet the best way possible."),
  ];
  if (target) {
    lines.push("", tr("Target website, portal, or service: {0}", [target]));
  }
  if (goal) {
    lines.push(tr("What I want to do with it: {0}", [goal]));
  }
  lines.push(
    "",
    tr("Access scope: {0}.", [scope]),
    tr("Please check the official MCP catalog first with connector_studio, otherwise probe for an API or use local Playwright + Co-Pilot Live Browser View, collect any credentials via show_ui (format='password'), create the connector, and test it end-to-end."),
  );
  return lines.join("\n");
}

// customTransportBadge returns a human badge label for custom HTTP API
// ("http_tools") and Playwright browser ("playwright") connectors.
export function customTransportBadge(
  transport: string | undefined,
  toolCount?: number,
): string | null {
  const suffix =
    typeof toolCount === "number" && toolCount > 0
      ? ` · ${tr(toolCount === 1 ? "{0} tool" : "{0} tools", [toolCount])}`
      : "";
  switch ((transport ?? "").trim().toLowerCase()) {
    case "http_tools":
      return tr("Custom API{0}", [suffix]);
    case "playwright":
      return tr("Browser automation{0}", [suffix]);
    default:
      return null;
  }
}
