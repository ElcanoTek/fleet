import { t as tr } from "@/app/lib/i18n";
// Settings → Branding — demo mode's live rebrand (docs/BRANDING.md, "Demo
// mode"). A presenter puts a prospect's logo, colors and name on this Fleet
// and resets it afterwards. It changes the whole Fleet for everyone, the
// sign-in page included, so it exists only where FLEET_DEMO_MODE is on: the
// API answers 404 elsewhere, and this page is then the not-found page.
//
// The logo is saved as soon as it is chosen (the upload is the action);
// everything else is a draft, shown in the preview, until Save branding.

import { useCallback, useId, useRef, useState, type ReactNode } from "react";
import { LoadingLogo } from "@/app/chat/ui/LoadingLogo";
import { responseErrorText } from "@/app/lib/responseError";
import { refreshClientConfig, SPINNER_STYLES, type SpinnerStyle } from "@/app/lib/useClientConfig";
import { redirectToLogin } from "@/app/settings/lib/getGated";
import { useCancellableFetch } from "@/app/shared/hooks/useCancellableFetch";
import { errorMessage } from "@/app/shared/lib/errorMessage";
import { NoticeBanner } from "@/app/shared/ui/NoticeBanner";
import { NotFound } from "@/app/shared/ui/NotFound";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { cn } from "@/lib/utils";
import { FormActions, InlineConfirmButton, MissingFieldsHint } from "../ui/atoms";
import { ConnField, ConnPanel, ConnPanelHead, ConnPanelSub, SetSection } from "../ui/panels";
import { buttonColors, HEX_COLOR, PRESETS } from "./palette";

const API = "/api/demo-branding";
const LOGO_MAX_BYTES = 1 << 20;
const LOGO_TYPES = ".png,.jpg,.jpeg,.webp,.svg,image/png,image/jpeg,image/webp,image/svg+xml";

type Overrides = {
  app_name: string;
  login_title: string;
  login_tagline: string;
  spinner_style: SpinnerStyle | "";
  primary_color: string;
  accent_color: string;
  light_bg: string;
  dark_bg: string;
};

type State = {
  overrides: Overrides;
  defaults: Overrides;
  has_logo: boolean;
  logo_url: string;
  revision: number;
};

// Fleet's own palette (globals.css), for a color neither the demo nor the
// bundle sets.
const FLEET_COLORS = { primary_color: "#7272ab", accent_color: "#7c84d6", light_bg: "#f4f6fb", dark_bg: "#1a0b1e" };
type ColorKey = keyof typeof FLEET_COLORS;

const COLOR_FIELDS: readonly { key: ColorKey; label: string }[] = [
  { key: "primary_color", label: tr("Primary color") },
  { key: "accent_color", label: tr("Accent color") },
  { key: "light_bg", label: tr("Light background") },
  { key: "dark_bg", label: tr("Dark background") },
];

const SPINNER_LABELS: Record<SpinnerStyle, string> = {
  ring: tr("Ring"),
  halo: tr("Halo"),
  pulse: tr("Pulse"),
  orbit: tr("Orbit"),
};

export default function BrandingPage() {
  const [draft, setDraft] = useState<Overrides | null>(null);
  const [busy, setBusy] = useState(false);
  // Save or Reset is in flight: the draft's controls wait. A logo upload does
  // not hold them, since it leaves the draft alone.
  const [saving, setSaving] = useState(false);
  const hintId = useId();
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);

  const { data: state, setData: setState, loading, error: loadError, reload } = useCancellableFetch(
    useCallback(async (signal: AbortSignal): Promise<State | "absent" | null> => {
      const res = await fetch(API, { cache: "no-store", signal });
      if (res.status === 401) {
        redirectToLogin();
        return null;
      }
      if (res.status === 404) return "absent";
      if (!res.ok) throw new Error(await responseErrorText(res, tr("Request failed")));
      return (await res.json()) as State;
    }, []),
    [],
  );

  // change sends one mutation, then has the whole app (sidebar, palette, tab)
  // pick it up. It resolves to the new state, or null when it failed.
  const change = async (path: string, init: RequestInit, done: string, failed: string): Promise<State | null> => {
    setBusy(true);
    setError(null);
    setNotice(null);
    try {
      const res = await fetch(path, init);
      if (res.status === 401) {
        redirectToLogin();
        return null;
      }
      if (!res.ok) throw new Error(await responseErrorText(res, failed));
      const next = (await res.json()) as State;
      setState(next);
      await refreshClientConfig();
      setNotice(done);
      return next;
    } catch (err) {
      setError(errorMessage(err, failed));
      return null;
    } finally {
      setBusy(false);
    }
  };

  if (state === "absent") return <NotFound />;
  const title = tr("Branding");
  if (!state) {
    return (
      <SetSection title={title}>
        {loadError ? (
          <div className="flex items-center gap-3">
            <NoticeBanner tone="danger" className="flex-1">{loadError}</NoticeBanner>
            <Button type="button" variant="outline" size="sm" onClick={() => void reload()}>{tr("Retry")}</Button>
          </div>
        ) : loading ? (
          <p className="text-[0.8rem] text-[var(--color-text-muted)]">{tr("Loading…")}</p>
        ) : null}
      </SetSection>
    );
  }

  const values = draft ?? state.overrides;
  const set = (patch: Partial<Overrides>) => {
    setNotice(null);
    setDraft({ ...values, ...patch });
  };
  const fallbackColor = (key: ColorKey) => state.defaults[key] || FLEET_COLORS[key];
  // A half-typed code previews as the fallback, never as a broken color.
  const color = (key: ColorKey) => (HEX_COLOR.test(values[key]) ? values[key] : fallbackColor(key));
  const badColors = COLOR_FIELDS.filter(({ key }) => values[key] !== "" && !HEX_COLOR.test(values[key]));
  const dirty = (Object.keys(state.overrides) as (keyof Overrides)[]).some((k) => values[k] !== state.overrides[k]);
  const logoSrc = state.logo_url || "/logos/fleet-mark.svg";

  const uploadLogo = (file: File) => {
    if (file.size > LOGO_MAX_BYTES) {
      setNotice(null);
      setError(tr("the logo is larger than 1 MB"));
      return;
    }
    const body = new FormData();
    body.append("file", file);
    void change(`${API}/logo`, { method: "POST", body }, tr("Logo updated."), tr("Upload failed"));
  };
  // finish drops the draft once the server holds it, unless it has been edited
  // since it was sent.
  const finish = async (sent: Promise<State | null>) => {
    setSaving(true);
    const next = await sent;
    if (next) setDraft((now) => (now === draft ? null : now));
    setSaving(false);
  };
  const save = () =>
    finish(
      change(
        API,
        { method: "PUT", headers: { "Content-Type": "application/json" }, body: JSON.stringify(values) },
        tr("Branding saved. Others see it when they next load a page."),
        tr("Save failed"),
      ),
    );
  const reset = () =>
    finish(change(API, { method: "DELETE" }, tr("Branding is back to the default."), tr("Reset failed")));

  return (
    <SetSection
      title={title}
      intro={tr("Dress this demo in a prospect's brand. Changes apply to everyone who uses it, and to the sign-in page.")}
    >
      <Preview
        appName={values.app_name.trim() || state.defaults.app_name}
        logoSrc={logoSrc}
        spinner={values.spinner_style || "halo"}
        primary={color("primary_color")}
        accent={color("accent_color")}
      />

      <ConnPanel>
        <ConnPanelHead title={tr("Logo")} />
        <ConnPanelSub>{tr("PNG, SVG, WebP or JPG, up to 1 MB. A logo is applied as soon as you choose it.")}</ConnPanelSub>
        <LogoDrop busy={busy} onFile={uploadLogo}>
          {state.has_logo ? (
            <Button
              type="button"
              variant="ghost"
              size="sm"
              disabled={busy}
              onClick={() => void change(`${API}/logo`, { method: "DELETE" }, tr("Logo removed."), tr("Request failed"))}
            >
              {tr("Remove logo")}
            </Button>
          ) : null}
        </LogoDrop>
      </ConnPanel>

      <fieldset disabled={saving} className="m-0 min-w-0 border-0 p-0">
        <ConnPanel>
          <ConnPanelHead title={tr("Loading spinner")} />
          <ConnPanelSub>{tr("Shown around the logo while the assistant works.")}</ConnPanelSub>
          <div className="grid grid-cols-[repeat(auto-fit,minmax(7rem,1fr))] gap-[0.6rem]">
            {SPINNER_STYLES.map((style) => (
              <Choice key={style} chosen={values.spinner_style === style} onChoose={() => set({ spinner_style: style })}>
                {/* A picture of the choice, not something loading. */}
                <span aria-hidden="true">
                  <LoadingLogo size={44} overrideSrc={logoSrc} overrideStyle={style} color={color("primary_color")} />
                </span>
                {SPINNER_LABELS[style]}
              </Choice>
            ))}
          </div>
        </ConnPanel>

        <ConnPanel>
          <ConnPanelHead title={tr("Colors")} />
          <ConnPanelSub>{tr("Start from a palette or set your own. Button text is kept readable for you.")}</ConnPanelSub>
          <div className="mb-4 flex flex-wrap gap-2">
            {PRESETS.map((preset) => (
              <Choice
                key={preset.id}
                row
                chosen={values.primary_color === preset.primary && values.accent_color === preset.accent}
                onChoose={() => set({ primary_color: preset.primary, accent_color: preset.accent })}
              >
                <span aria-hidden="true" className="flex">
                  <span className="size-4 rounded-full" style={{ backgroundColor: preset.primary }} />
                  <span className="-ms-1.5 size-4 rounded-full" style={{ backgroundColor: preset.accent }} />
                </span>
                {preset.name}
              </Choice>
            ))}
          </div>
          <div className="grid grid-cols-[repeat(auto-fit,minmax(15rem,1fr))] gap-[0.8rem]">
            {COLOR_FIELDS.map(({ key, label }) => (
              <ColorField
                key={key}
                label={label}
                value={values[key]}
                shown={color(key)}
                onChange={(v) => set({ [key]: v })}
              />
            ))}
          </div>
        </ConnPanel>

        <ConnPanel>
          <ConnPanelHead title={tr("Identity")} />
          <ConnPanelSub>{tr("Leave a field empty to use the default shown in it.")}</ConnPanelSub>
          <div className="grid gap-[0.8rem]">
            <ConnField label={tr("App name")}>
              <Input
                value={values.app_name}
                maxLength={80}
                placeholder={state.defaults.app_name}
                onChange={(e) => set({ app_name: e.target.value })}
              />
            </ConnField>
            <ConnField label={tr("Sign-in title")}>
              <Input
                value={values.login_title}
                maxLength={120}
                placeholder={state.defaults.login_title}
                onChange={(e) => set({ login_title: e.target.value })}
              />
            </ConnField>
            <ConnField label={tr("Sign-in tagline")}>
              <Input
                value={values.login_tagline}
                maxLength={240}
                placeholder={state.defaults.login_tagline}
                onChange={(e) => set({ login_tagline: e.target.value })}
              />
            </ConnField>
          </div>
        </ConnPanel>
      </fieldset>

      {error ? <NoticeBanner tone="danger" className="mb-3">{error}</NoticeBanner> : null}
      {notice ? <NoticeBanner tone="success" className="mb-3">{notice}</NoticeBanner> : null}
      <FormActions
        hint={<MissingFieldsHint id={hintId} missing={[]} invalid={badColors.map(({ label }) => label)} />}
      >
        <InlineConfirmButton
          label={tr("Reset to default")}
          confirmLabel={tr("Confirm reset")}
          disabled={busy}
          onConfirm={() => void reset()}
        />
        <Button
          type="button"
          size="sm"
          disabled={busy || !dirty || badColors.length > 0}
          aria-describedby={badColors.length > 0 ? hintId : undefined}
          onClick={() => void save()}
        >
          {saving ? tr("Saving…") : tr("Save branding")}
        </Button>
      </FormActions>
    </SetSection>
  );
}

function Preview({
  appName,
  logoSrc,
  spinner,
  primary,
  accent,
}: {
  appName: string;
  logoSrc: string;
  spinner: SpinnerStyle;
  primary: string;
  accent: string;
}) {
  const button = buttonColors(primary);
  return (
    <ConnPanel>
      <ConnPanelHead title={tr("Live preview")} />
      <div data-testid="branding-preview" className="mt-3 overflow-hidden rounded-md border border-[var(--color-border)]">
        <div className="flex items-center gap-2.5 border-b border-[var(--color-border)] bg-[var(--color-surface-1)] px-4 py-3">
          <img src={logoSrc} alt="" className="h-7 w-auto max-w-[8rem] object-contain" />
          <span translate="no" className="min-w-0 truncate font-heading text-[0.95rem] font-bold text-[var(--color-text-primary)]">
            {appName}
          </span>
        </div>
        <div className="flex flex-wrap items-center gap-5 px-4 py-5">
          <LoadingLogo size={48} overrideSrc={logoSrc} overrideStyle={spinner} color={primary} />
          {/* Samples, not controls: nothing here can be pressed. */}
          <span
            className="rounded-md px-3 py-2 text-[0.85rem] font-semibold"
            style={{ backgroundColor: button.fill, color: button.text }}
          >
            {tr("Sample button")}
          </span>
          <span
            className="rounded-[var(--radius-pill)] border px-3 py-1 text-[0.75rem] font-medium text-[var(--color-text-primary)]"
            style={{ borderColor: accent, backgroundColor: `color-mix(in srgb, ${accent} 18%, transparent)` }}
          >
            {tr("Accent")}
          </span>
        </div>
      </div>
    </ConnPanel>
  );
}

/** One option of a set, pressed when chosen. */
function Choice({ chosen, onChoose, row = false, children }: {
  chosen: boolean;
  onChoose: () => void;
  row?: boolean;
  children: ReactNode;
}) {
  return (
    <button
      type="button"
      aria-pressed={chosen}
      onClick={onChoose}
      className={cn(
        "flex items-center border text-[0.78rem] font-medium text-[var(--color-text-primary)] transition focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)] disabled:cursor-not-allowed disabled:opacity-60",
        row ? "gap-2 rounded-[var(--radius-pill)] px-3 py-1.5" : "flex-col gap-2.5 rounded-md px-3 py-4",
        chosen
          ? "border-[var(--color-accent)] bg-[color-mix(in_srgb,var(--color-accent)_15%,transparent)]"
          : "border-[var(--color-border)] hover:bg-[var(--color-overlay-soft)]",
      )}
    >
      {children}
    </button>
  );
}

function LogoDrop({ busy, onFile, children }: { busy: boolean; onFile: (file: File) => void; children: ReactNode }) {
  const input = useRef<HTMLInputElement>(null);
  const [over, setOver] = useState(false);
  return (
    <div
      data-testid="logo-drop"
      onDragOver={(e) => {
        e.preventDefault();
        setOver(true);
      }}
      onDragLeave={() => setOver(false)}
      onDrop={(e) => {
        e.preventDefault();
        setOver(false);
        const file = e.dataTransfer.files[0];
        if (file && !busy) onFile(file);
      }}
      className={cn(
        "flex flex-wrap items-center gap-3 rounded-md border border-dashed px-4 py-5",
        over
          ? "border-[var(--color-accent)] bg-[color-mix(in_srgb,var(--color-accent)_10%,transparent)]"
          : "border-[var(--color-border-strong)]",
      )}
    >
      <input
        ref={input}
        type="file"
        accept={LOGO_TYPES}
        aria-label={tr("Logo file")}
        className="hidden"
        onChange={(e) => {
          const file = e.target.files?.[0];
          // Cleared, so choosing the same file again is a change.
          e.target.value = "";
          if (file) onFile(file);
        }}
      />
      <Button type="button" variant="outline" size="sm" disabled={busy} onClick={() => input.current?.click()}>
        {tr("Choose logo")}
      </Button>
      <span className="text-[0.78rem] text-[var(--color-text-muted)]">{tr("or drop an image here")}</span>
      {children}
    </div>
  );
}

function ColorField({ label, value, shown, onChange }: {
  label: string;
  /** The code typed or picked, "" for the default. */
  value: string;
  /** The color in effect, for the swatch. */
  shown: string;
  onChange: (value: string) => void;
}) {
  const id = useId();
  const bad = value !== "" && !HEX_COLOR.test(value);
  return (
    <div className="grid gap-[0.3rem]">
      <label htmlFor={id} className="text-[0.72rem] font-medium text-[var(--color-text-secondary)]">{label}</label>
      <div className="flex items-center gap-2">
        <input
          type="color"
          aria-label={tr("Pick: {0}", [label])}
          value={shown.toLowerCase()}
          onChange={(e) => onChange(e.target.value)}
          className="size-10 shrink-0 cursor-pointer rounded-md border border-[var(--color-border)] bg-transparent p-1"
        />
        <Input
          id={id}
          dir="ltr"
          value={value}
          maxLength={7}
          placeholder={shown}
          aria-invalid={bad || undefined}
          onChange={(e) => onChange(e.target.value.trim())}
        />
        {value ? (
          <Button type="button" variant="ghost" size="sm" aria-label={tr("Clear: {0}", [label])} onClick={() => onChange("")}>
            {tr("Clear")}
          </Button>
        ) : null}
      </div>
      {bad ? (
        <span className="text-[0.72rem] text-[var(--color-danger)]">{tr("a color must look like #1a2b3c")}</span>
      ) : null}
    </div>
  );
}
