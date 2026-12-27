import { localizeField } from "@/app/lib/i18n/bundle";
import { useEffect, useState } from "react";
import { setBundleLocalizations, bundleText } from "@/app/lib/i18n";
import { DEFAULT_PILLS, type ProtocolPill } from "@/app/chat/ui/protocolPills";
import {
  currentAdvancedModel,
  currentDefaultModel,
  currentPinnedModels,
  setModelTiers,
  type ModelTiersConfig,
  type PinnedModel,
} from "@/app/lib/modelAliases";

// useClientConfig fetches the active client's runtime config from
// /api/client-config (which proxies chat-server's member-gated /client-config)
// so the chat UI renders client-agnostic branding + empty-state pills instead
// of hardcoded strings. It falls back to neutral defaults on error / while
// loading, so the experience is never blank and never client-specific by
// accident. The last successful payload is cached at module scope so a
// remount (crossing between /chat and /orchestrator) re-renders the real
// branding immediately instead of flashing the defaults.
//
// The endpoint is member-gated, so this hook is only ever called from
// authenticated surfaces (the chat experience). Pre-auth surfaces (the login
// card) must NOT depend on it — they use neutral hardcoded defaults instead.

// The neutral default shown until /api/client-config answers. (The Next.js
// tier read a build-time NEXT_PUBLIC_APP_NAME here; the server-rendered
// bootstrap now carries the deployment's real name to every page — ADR-0091.)
const APP_NAME = "Fleet";

export type ClientSupportContact = {
  label: string;
  mobile_label?: string;
  email: string;
  title?: string;
  message?: string;
  subject?: string;
};

/** The loading animations a demo rebrand can choose (Go: demoOverrides). */
export const SPINNER_STYLES = ["ring", "halo", "pulse", "orbit"] as const;
export type SpinnerStyle = (typeof SPINNER_STYLES)[number];

export type ClientBranding = {
  app_name: string;
  login_title: string;
  login_tagline: string;
  share_title: string;
  share_description: string;
  // Web path of the bundle's brand mark, or "" when it declares none (the nav
  // rail then renders fleet's own). The backend only sets this when a file
  // actually backed branding.logo at load, so an empty string means "no logo",
  // never "logo configured but broken".
  logo_url?: string;
  // Web path of the bundle's animated loading logo (branding.loading_logo),
  // absent when it declares none.
  loading_logo_url?: string;
  // Demo mode only (Settings → Branding): the animation around the mark, and a
  // counter that moves with every rebrand (applyThemeRevision).
  spinner_style?: SpinnerStyle;
  theme_revision?: number;
  // Optional support contact button + dialog copy configured in the bundle's
  // branding.support block.
  support?: ClientSupportContact;
};

// Neutral, client-agnostic branding. Mirrors config/default/manifest.yaml's
// `branding` block so the bare fleet experience matches the generic bundle.
const DEFAULT_BRANDING_SOURCE: ClientBranding = {
  app_name: APP_NAME,
  login_title: "Welcome aboard.",
  login_tagline: "Sign in to your workspace and pick up where you left off.",
  share_title: `${APP_NAME} — your team's AI workspace`,
  share_description:
    "Persistent multi-turn conversations with real tool use across files, data, and the web.",
};

export type UseClientConfig = {
  branding: ClientBranding;
  pills: ProtocolPill[];
  // The workspace's effective model tiers (#1187), null until a
  // /api/client-config payload has resolved in this page's lifetime. When it
  // lands, setModelTiers() has ALREADY installed the pair module-wide — this
  // field exists so a consumer can react to the arrival itself (e.g. adopting
  // the live default for a not-yet-started conversation).
  models: {
    defaultModel: string;
    advancedModel: string;
    // Operator pins (FLEET_PINNED_MODELS) from the same payload.
    pinned: ReadonlyArray<PinnedModel>;
  } | null;
  teamChatsSharedByDefault?: boolean;
  // FLEET_DEMO_MODE is on: this Fleet can be rebranded in Settings → Branding.
  demoMode?: boolean;
  loading: boolean;
};

type ClientConfigResponse = {
  localizations?: Record<string, Record<string, string>>;
  branding?: Partial<ClientBranding>;
  empty_state?: { cards?: ProtocolPill[] };
  models?: ModelTiersConfig;
  team_chats_shared_by_default?: boolean;
  demo_mode?: boolean;
};

/** Translate only the bundle's presentation fields; option values and form
 * keys stay stable, including when the resulting prompt uses those values. */
export function localizeBundlePill(pill: ProtocolPill): ProtocolPill {
  return {
    ...pill,
    section: bundleText(pill.section),
    title: bundleText(pill.title),
    desc: bundleText(pill.desc),
    cta: bundleText(pill.cta),
    ...(pill.promptTemplate ? { promptTemplate: bundleText(pill.promptTemplate) } : {}),
    ...(pill.starterPrompt ? { starterPrompt: bundleText(pill.starterPrompt) } : {}),
    ...(pill.fields ? { fields: pill.fields.map(localizeField) } : {}),
  };
}

export function localizeBranding(branding: ClientBranding): ClientBranding {
  const support = branding.support;
  return {
    ...branding,
    login_title: bundleText(branding.login_title),
    login_tagline: bundleText(branding.login_tagline),
    share_title: bundleText(branding.share_title),
    share_description: bundleText(branding.share_description),
    ...(support ? { support: {
      ...support,
      label: bundleText(support.label),
      ...(support.mobile_label ? { mobile_label: bundleText(support.mobile_label) } : {}),
      ...(support.title ? { title: bundleText(support.title) } : {}),
      ...(support.message ? { message: bundleText(support.message) } : {}),
      ...(support.subject ? { subject: bundleText(support.subject) } : {}),
    } } : {}),
  };
}

export const DEFAULT_BRANDING = localizeBranding(DEFAULT_BRANDING_SOURCE);

// The last successful /api/client-config payload, cached at module scope.
// Chat ⇄ Operations Center is ordinary route navigation (two routes, one
// rail), so crossing surfaces remounts the shell — and this hook with it.
// Without the cache every crossing restarted from the neutral defaults and
// the rail's brand row flashed the default app name until the re-fetch
// resolved; seeding state from the cache renders the last-known branding on
// the first frame instead. The fetch still runs on every mount so a
// long-lived page picks up config changes. Hydration stays consistent: the
// fetch only ever runs in a browser effect, so on the server and on any
// initial document load the cache is empty and both sides render defaults.
let cachedConfig: {
  branding: ClientBranding;
  pills: ProtocolPill[];
  models: {
    defaultModel: string;
    advancedModel: string;
    // Operator pins (FLEET_PINNED_MODELS) from the same payload.
    pinned: ReadonlyArray<PinnedModel>;
  } | null;
  teamChatsSharedByDefault: boolean;
  demoMode: boolean;
} | null = null;

// Module-scope reader so the useState initializers don't read a mutable
// module binding directly from the component body (react-hooks/purity —
// same pattern as nowMs in chat-experience.tsx).
const readCachedConfig = () => cachedConfig;

// Every mounted hook instance subscribes to cache updates, so ONE successful
// fetch — the shell's, say — reaches every consumer on the page. Without this
// each instance depended on its own request: a second consumer (the task
// form) whose duplicate fetch transiently failed kept `models: null` while the
// module-wide tiers had already moved, and never adopted them.
const subscribers = new Set<() => void>();
function publishCachedConfig(): void {
  for (const notify of subscribers) notify();
}

// Monotonic request/apply counters: the shell and the task modal each hold the
// hook, and focus / online refreshes overlap, so two fetches can be in flight
// at once. Without this an older response landing last would broadcast the
// obsolete tier pair and drag a pristine form back to the previous default —
// and stay there for as long as the tab kept refreshing.
let configFetchSeq = 0;
let configAppliedSeq = 0;

export function __resetClientConfigCacheForTests() {
  cachedConfig = null;
  configFetchSeq = 0;
  configAppliedSeq = 0;
}

// applyThemeRevision points the page's palette stylesheet and tab icon at a
// demo rebrand's revision, so an open page repaints without a reload. Without
// a revision (every Fleet that is not a demo box) it touches nothing.
export function applyThemeRevision(revision: number | undefined): void {
  if (!revision || typeof document === "undefined") return;
  for (const path of ["/api/theme", "/api/brand/logo"]) {
    for (const link of document.head.querySelectorAll<HTMLLinkElement>(`link[href^="${path}"]`)) {
      const href = `${path}?v=${revision}`;
      if (link.getAttribute("href") !== href) link.setAttribute("href", href);
    }
  }
}

// refreshClientConfig fetches /api/client-config once and publishes the result
// to every mounted hook instance. The hook calls it on mount; the chat shell
// also calls it on tab / network return and on its periodic probe, so an
// admin's model-tier change reaches an open tab together with the lockdown
// allow-list it drives (server-config) — the two snapshots must move as one,
// or a new lockdown chat could start on a default the server no longer
// accepts. Resolves true when a payload landed, false on any failure (the
// caller keeps whatever it had).
export async function refreshClientConfig(): Promise<boolean> {
  configFetchSeq += 1;
  const seq = configFetchSeq;
  try {
    const res = await fetch("/api/client-config", { cache: "no-store" });
    if (!res.ok) throw new Error(`client-config ${res.status}`);
    const data = (await res.json()) as ClientConfigResponse;
    // A newer response already won; this one is history.
    if (seq <= configAppliedSeq) return false;
    configAppliedSeq = seq;
    setBundleLocalizations(data.localizations);
    // Merge over neutral defaults so a partial branding block still renders.
    const cards = data.empty_state?.cards;
    // Install the workspace tier pair module-wide BEFORE any state update,
    // so the re-render this triggers already reads the live slugs.
    setModelTiers(data.models);
    cachedConfig = {
      branding: localizeBranding({ ...DEFAULT_BRANDING_SOURCE, ...(data.branding ?? {}) }),
      pills: Array.isArray(cards) && cards.length > 0 ? cards.map(localizeBundlePill) : DEFAULT_PILLS,
      models: {
        defaultModel: currentDefaultModel(),
        advancedModel: currentAdvancedModel(),
        pinned: currentPinnedModels(),
      },
      teamChatsSharedByDefault: Boolean(data.team_chats_shared_by_default),
      demoMode: data.demo_mode === true,
    };
    applyThemeRevision(cachedConfig.branding.theme_revision);
    publishCachedConfig();
    return true;
  } catch {
    // Keep whatever the state was seeded with — the cached config on a
    // remount, the neutral defaults otherwise. Never blank, never
    // client-specific by accident.
    return false;
  }
}

export function useClientConfig(enabled = true): UseClientConfig {
  const [branding, setBranding] = useState<ClientBranding>(
    () => readCachedConfig()?.branding ?? DEFAULT_BRANDING,
  );
  const [pills, setPills] = useState<ProtocolPill[]>(() => readCachedConfig()?.pills ?? DEFAULT_PILLS);
  const [models, setModels] = useState<UseClientConfig["models"]>(
    () => readCachedConfig()?.models ?? null,
  );
  const [teamChatsSharedByDefault, setTeamChatsSharedByDefault] = useState<boolean>(
    () => readCachedConfig()?.teamChatsSharedByDefault ?? false,
  );
  const [demoMode, setDemoMode] = useState<boolean>(() => readCachedConfig()?.demoMode ?? false);
  const [loading, setLoading] = useState(() => enabled && readCachedConfig() === null);

  useEffect(() => {
    if (!enabled) return;
    let cancelled = false;

    void (async () => {
      await refreshClientConfig();
      if (!cancelled) setLoading(false);
    })();

    return () => {
      cancelled = true;
    };
  }, [enabled]);

  // Apply any instance's successful fetch to this instance's state.
  useEffect(() => {
    const apply = () => {
      const cached = readCachedConfig();
      if (!cached) return;
      setBranding(cached.branding);
      setPills(cached.pills);
      setModels(cached.models);
      setTeamChatsSharedByDefault(cached.teamChatsSharedByDefault);
      setDemoMode(cached.demoMode);
      setLoading(false);
    };
    subscribers.add(apply);
    return () => {
      subscribers.delete(apply);
    };
  }, []);

  return { branding, pills, models, teamChatsSharedByDefault, demoMode, loading };
}
