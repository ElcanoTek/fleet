import { t as tr } from "@/app/lib/i18n";
import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  type ButtonHTMLAttributes,
  type ReactNode,
} from "react";
import {
  useClientConfig,
  type ClientSupportContact,
} from "@/app/lib/useClientConfig";
import { cn } from "@/lib/utils";
import { DialogShell } from "./DialogShell";
import { Icon } from "./Icon";
import { copyText } from "@/app/shared/lib/clipboard";

// PageTopBar — the shared top header for Chat and the Operations Center (#169).
// One bordered bar so the two views read identically: a mobile sidebar toggle +
// the view title on the left, and optional right-aligned actions. The
// Operations Center renders it with just a title; Chat renders it with the same
// title treatment plus its header controls (search, shortcuts, memories,
// details) in the actions slot. When the client bundle configures
// branding.support, a prominent support contact button is rendered in the
// right-hand bar across every surface (Chat, Operations Center, Settings, and
// Guides) and opens a dialog with the configured message, copyable email, and
// mailto: action.
//
// Room. The actions keep their width and the title gives way: a button pushed
// past the edge, or cut off by it, cannot be read or pressed (a translated
// label is longer than the English one, and the sidebar can take up to 45% of
// the window). The title and the subtitle are ours, so they wrap between
// words rather than being cut short (docs/WEB-UI-RULES.md). When the title
// would need more than two lines beside the buttons, or would have a word
// broken, the bar collapses its buttons to their icons (data-compact): a
// TopBarButton keeps its word as its accessible name and shows it as a
// tooltip, and so does the support button with its label. The subtitle shows
// where it fits in two lines, and is otherwise kept for screen readers. A
// button a page builds itself (Chat's Dashboard) keeps its word.

// Whether the bar has collapsed its buttons to their icons.
const TopBarCompact = createContext(false);

// Whether the title, as laid out now, takes two lines at most with no word
// broken across two.
function titleFits(title: HTMLElement): boolean {
  const range = document.createRange();
  range.selectNodeContents(title);
  const lineOf = (r: DOMRect) => Math.round(r.top);
  const lines = new Set(Array.from(range.getClientRects()).filter((r) => r.width > 0).map(lineOf));
  if (lines.size > 2) return false;
  const walker = document.createTreeWalker(title, NodeFilter.SHOW_TEXT);
  for (let node = walker.nextNode(); node; node = walker.nextNode()) {
    for (const word of (node.textContent ?? "").matchAll(/\S+/g)) {
      range.setStart(node, word.index);
      range.setEnd(node, word.index + word[0].length);
      if (new Set(Array.from(range.getClientRects()).filter((r) => r.width > 0).map(lineOf)).size > 1) return false;
    }
  }
  return true;
}

export type TopBarButtonProps = Omit<
  ButtonHTMLAttributes<HTMLButtonElement>,
  "children" | "aria-label"
> & {
  icon: string;
  // The word on the button, already translated. It is the button's accessible
  // name in both forms, and its tooltip once the bar shows the icon alone.
  label: string;
};

// TopBarButton — a page's primary action in its PageTopBar (New patrol, New
// task): an icon and a word, or the icon alone when the bar has no room for
// the word.
export function TopBarButton({ icon, label, className, type = "button", ...rest }: TopBarButtonProps) {
  const compact = useContext(TopBarCompact);
  return (
    <button
      {...rest}
      type={type}
      aria-label={label}
      data-tip-bottom={compact ? label : undefined}
      data-tip-align={compact ? "end" : undefined}
      className={cn(
        "inline-flex h-9 shrink-0 items-center justify-center gap-1.5 rounded-[var(--radius-md)] bg-[var(--color-primary-fill)] px-3.5 text-[0.8125rem] font-semibold text-[var(--color-on-primary-fill)] transition hover:bg-[var(--color-primary-fill-hover)] focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)] sm:h-8",
        "group-data-[compact]/topbar:w-9 group-data-[compact]/topbar:px-0 sm:group-data-[compact]/topbar:w-8",
        className,
      )}
    >
      <Icon name={icon} className="size-4 shrink-0" />
      <span className="whitespace-nowrap group-data-[compact]/topbar:hidden">{label}</span>
    </button>
  );
}

export type PageTopBarProps = {
  title: string;
  // One line under the title saying what the page is (Patrols).
  subtitle?: string;
  // A sprite icon in a tile before the title.
  icon?: string;
  // Opens the off-canvas conversation/nav sidebar on narrow viewports.
  onMenu: () => void;
  // Right-aligned controls (Chat supplies its header buttons here; Ops omits).
  actions?: ReactNode;
  // Optional override for tests; defaults to branding.support from useClientConfig.
  support?: ClientSupportContact;
};

function buildMailtoHref(contact: ClientSupportContact): string {
  const email = contact.email.trim().replaceAll("%", "%25");
  const subject = contact.subject?.trim();
  if (!subject) {
    return `mailto:${email}`;
  }
  return `mailto:${email}?subject=${encodeURIComponent(subject)}`;
}

export function PageTopBar({ title, subtitle, icon, onMenu, actions, support }: PageTopBarProps) {
  const clientConfig = useClientConfig(false);
  const activeSupport = support ?? clientConfig?.branding?.support;
  const hasSupport = Boolean(
    activeSupport?.label?.trim() && activeSupport?.email?.trim(),
  );
  const mobileSupportLabel = activeSupport?.mobile_label?.trim() || tr("Help");
  const supportAriaLabel = activeSupport?.label
    ? activeSupport.label.toLowerCase().includes(mobileSupportLabel.toLowerCase())
      ? activeSupport.label
      : `${mobileSupportLabel} — ${activeSupport.label}`
    : undefined;
  const [dialogOpen, setDialogOpen] = useState(false);
  const [copied, setCopied] = useState(false);
  const copyTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const headerRef = useRef<HTMLElement | null>(null);
  const titleRef = useRef<HTMLHeadingElement | null>(null);
  const subtitleRef = useRef<HTMLParagraphElement | null>(null);
  const [compact, setCompact] = useState(false);
  const [subtitleHidden, setSubtitleHidden] = useState(false);
  const fitted = useRef({ compact: false, subtitleHidden: false });

  // Collapses the buttons to their icons exactly when the title, beside them
  // with their words showing, would take more than two lines or break a word,
  // and then shows the subtitle only if it fits in two lines (a sentence
  // squeezed into a column beside a wide sidebar ran to eight). Each is
  // measured in one form every time (the attributes lifted for the reading,
  // all before the browser paints), so the answer never depends on the form
  // the bar was in, and cannot flip back and forth.
  const fit = useCallback(() => {
    const header = headerRef.current;
    const title = titleRef.current;
    if (!header || !title) return;
    // jsdom lays nothing out: no answer to give there.
    if (typeof document.createRange().getClientRects !== "function") return;
    header.removeAttribute("data-compact");
    header.removeAttribute("data-subtitle-hidden");
    const nextCompact = !titleFits(title);
    header.toggleAttribute("data-compact", nextCompact);
    const subtitle = subtitleRef.current;
    let nextHidden = false;
    if (subtitle) {
      const line = parseFloat(getComputedStyle(subtitle).lineHeight);
      nextHidden = Number.isFinite(line) && subtitle.getBoundingClientRect().height > 2 * line + 1;
    }
    header.toggleAttribute("data-subtitle-hidden", nextHidden);
    if (nextCompact !== fitted.current.compact) setCompact(nextCompact);
    if (nextHidden !== fitted.current.subtitleHidden) setSubtitleHidden(nextHidden);
    fitted.current = { compact: nextCompact, subtitleHidden: nextHidden };
  }, []);
  // When the words change, when the page column changes size (a window or
  // sidebar resize), when a button comes, goes or changes its words, and once
  // the web fonts have loaded. Not after every render: Chat re-renders the bar
  // with each streamed token, and the reading forces a layout.
  //
  // The column, not the bar: the bar's height follows the subtitle fit()
  // shows or hides. And the buttons by what they hold, not by their size:
  // their width follows data-compact, and a size fit() changes inside a
  // ResizeObserver's own callback cannot be delivered that frame (the
  // browser reports a "ResizeObserver loop").
  const actionsRef = useRef<HTMLDivElement | null>(null);
  const hasActions = hasSupport || Boolean(actions);
  useLayoutEffect(() => {
    fit();
    const header = headerRef.current;
    if (!header) return;
    let live = true;
    const resized = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(() => fit());
    resized?.observe(header.parentElement ?? header);
    const changed = typeof MutationObserver === "undefined" ? null : new MutationObserver(() => fit());
    if (actionsRef.current) {
      changed?.observe(actionsRef.current, { childList: true, subtree: true, characterData: true });
    }
    void document.fonts?.ready.then(() => {
      if (live) fit();
    });
    return () => {
      live = false;
      resized?.disconnect();
      changed?.disconnect();
    };
  }, [fit, title, subtitle, hasActions, activeSupport?.label]);

  useEffect(() => {
    return () => {
      if (copyTimerRef.current) {
        clearTimeout(copyTimerRef.current);
      }
    };
  }, []);

  const handleCopyEmail = async () => {
    if (!activeSupport?.email) return;
    // A failed write leaves the email selectable in the card.
    if (!(await copyText(activeSupport.email.trim()))) return;
    setCopied(true);
    if (copyTimerRef.current) clearTimeout(copyTimerRef.current);
    copyTimerRef.current = setTimeout(() => setCopied(false), 2000);
  };

  return (
    <>
      <header
        ref={headerRef}
        data-testid="page-top-bar"
        data-compact={compact ? "" : undefined}
        data-subtitle-hidden={subtitleHidden ? "" : undefined}
        className="group/topbar flex items-center gap-3 border-b border-[var(--color-border)] px-4 pb-3 pt-[max(0.75rem,env(safe-area-inset-top))] sm:px-6"
      >
        {/* min-h matches the action-button size (size-11 / sm:size-8) so the bar
            is the same height whether or not a view supplies actions — Chat (with
            its header controls) and the Operations Center (none) line up exactly,
            with no height/title jump when switching between them. flex-1 +
            min-w-0: this side takes the room the actions leave, and gives it
            back first. */}
        <div className="flex min-h-11 min-w-0 flex-1 items-center gap-3 sm:min-h-8">
          <button
            aria-label={tr("Open sidebar")}
            data-sidebar-toggle=""
            className="inline-flex size-9 items-center justify-center rounded-md text-[var(--color-text-muted)] transition hover:bg-[var(--rail-hover)] hover:text-[var(--color-text-primary)] focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)] sm:hidden"
            type="button"
            onClick={onMenu}
          >
            <Icon name="menu" className="size-4" />
          </button>
          {icon ? (
            <span aria-hidden="true" className="picker-icon-tile hidden size-9 shrink-0 sm:grid">
              <Icon name={icon} className="size-[1.05rem]" />
            </span>
          ) : null}
          {subtitle ? (
            <div className="grid min-w-0 gap-px">
              <h1 ref={titleRef} className="text-[1.05rem] font-semibold leading-tight text-[var(--color-text-primary)]">
                {title}
              </h1>
              {/* Out of sight (still read out) where it would take more
                  than two lines; on a phone not shown at all. */}
              <p
                ref={subtitleRef}
                className="m-0 hidden text-[0.8125rem] leading-tight text-[var(--color-text-muted)] sm:block group-data-[subtitle-hidden]/topbar:sr-only"
              >
                {subtitle}
              </p>
            </div>
          ) : (
            <h1 ref={titleRef} className="min-w-0 text-[1.05rem] font-semibold text-[var(--color-text-primary)]">
              {title}
            </h1>
          )}
        </div>
        {hasActions ? (
          <div ref={actionsRef} className="flex shrink-0 items-center gap-1.5">
            {hasSupport && activeSupport ? (
              <button
                type="button"
                data-testid="support-contact-button"
                aria-label={supportAriaLabel}
                // The label, whole: in a tooltip that keyboard focus shows
                // too while the envelope shows alone, else on hover.
                title={compact ? undefined : activeSupport.label}
                data-tip-bottom={compact ? activeSupport.label : undefined}
                data-tip-align={compact ? "end" : undefined}
                onClick={() => {
                  setCopied(false);
                  setDialogOpen(true);
                }}
                className="inline-flex h-8 shrink-0 items-center gap-1.5 rounded-full border border-[color-mix(in_srgb,var(--color-primary)_42%,var(--color-border))] bg-[color-mix(in_srgb,var(--color-primary)_12%,var(--color-surface-1))] px-2.5 text-xs font-medium text-[var(--color-text-primary)] transition hover:border-[var(--color-primary)] hover:bg-[color-mix(in_srgb,var(--color-primary)_20%,var(--color-surface-1))] focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)] sm:max-w-[16rem] sm:px-3"
              >
                <Icon
                  name="mail"
                  className="size-3.5 shrink-0 text-[var(--color-primary)]"
                />
                <span className="sm:hidden group-data-[compact]/topbar:hidden">
                  {mobileSupportLabel}
                </span>
                <span className="hidden truncate sm:inline sm:group-data-[compact]/topbar:hidden">
                  {activeSupport.label}
                </span>
              </button>
            ) : null}
            {actions ? (
              <TopBarCompact.Provider value={compact}>
                <div className="flex shrink-0 items-center gap-1">{actions}</div>
              </TopBarCompact.Provider>
            ) : null}
          </div>
        ) : null}
      </header>
      {dialogOpen && hasSupport && activeSupport ? (
        <DialogShell
          label={activeSupport.title || activeSupport.label}
          scrimLabel={tr("Close support dialog")}
          onDismiss={() => setDialogOpen(false)}
          testId="support-contact-dialog"
          className="max-h-[calc(100dvh-2rem)] w-full max-w-md overflow-y-auto p-6"
        >
          <div className="flex items-start justify-between gap-3">
            <div className="flex items-center gap-2.5">
              <span className="inline-flex size-9 shrink-0 items-center justify-center rounded-lg border border-[color-mix(in_srgb,var(--color-primary)_35%,var(--color-border))] bg-[color-mix(in_srgb,var(--color-primary)_14%,var(--color-surface-2))] text-[var(--color-primary)]">
                <Icon name="mail" className="size-4" />
              </span>
              <h2 className="text-base font-semibold text-[var(--color-text-primary)]">
                {activeSupport.title || activeSupport.label}
              </h2>
            </div>
            <button
              type="button"
              aria-label={tr("Close")}
              onClick={() => setDialogOpen(false)}
              className="inline-flex size-8 items-center justify-center rounded-md text-[var(--color-text-muted)] transition hover:bg-[var(--rail-hover)] hover:text-[var(--color-text-primary)] focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)]"
            >
              <Icon name="close" className="size-4" />
            </button>
          </div>
          {activeSupport.message ? (
            <div className="mt-3 space-y-2 text-sm leading-relaxed text-[var(--color-text-secondary)]">
              {activeSupport.message
                .split(/\n{2,}/)
                .map((para) => para.trim())
                .filter(Boolean)
                .map((para, idx) => (
                  <p key={idx}>{para}</p>
                ))}
            </div>
          ) : null}
          <div className="mt-4 flex items-center justify-between gap-2 rounded-lg border border-[var(--color-border)] bg-[var(--color-surface-2)] px-3.5 py-2.5">
            <span
              data-testid="support-contact-email"
              className="select-all truncate font-mono text-sm font-medium text-[var(--color-text-primary)]"
            >
              {activeSupport.email}
            </span>
            <button
              type="button"
              data-testid="support-contact-copy"
              onClick={() => void handleCopyEmail()}
              className="inline-flex shrink-0 items-center gap-1.5 rounded-md border border-[var(--color-border)] bg-[var(--color-surface-1)] px-2.5 py-1 text-xs font-medium text-[var(--color-text-primary)] transition hover:bg-[var(--rail-hover)] focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)]"
            >
              {copied ? tr("Copied") : tr("Copy email")}
            </button>
          </div>
          <div className="mt-5 flex items-center justify-end gap-2">
            <button
              type="button"
              onClick={() => setDialogOpen(false)}
              className="inline-flex h-9 items-center justify-center rounded-lg border border-[var(--color-border)] bg-[var(--color-surface-1)] px-3.5 text-sm font-medium text-[var(--color-text-secondary)] transition hover:bg-[var(--rail-hover)] hover:text-[var(--color-text-primary)] focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)]"
            >
              {tr("Close")}
            </button>
            <a
              href={buildMailtoHref(activeSupport)}
              data-testid="support-contact-mailto"
              className="inline-flex h-9 items-center justify-center gap-1.5 rounded-lg bg-[var(--color-primary-fill)] px-4 text-sm font-medium text-[var(--color-on-primary-fill)] transition hover:bg-[var(--color-primary-fill-hover)] focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)]"
            >
              <span>{tr("Send email")}</span>
            </a>
          </div>
        </DialogShell>
      ) : null}
    </>
  );
}

export default PageTopBar;
