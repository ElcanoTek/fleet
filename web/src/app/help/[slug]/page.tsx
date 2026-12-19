import { getLanguage, t as tr } from "@/app/lib/i18n";
import { rich } from "@/app/lib/i18n/rich";
import { Link } from "@/app/lib/Link";
import { NotFound } from "@/app/shared/ui/NotFound";
import { GUIDES, findGuide, readGuide } from "../guideContent";
import { extractHeadings } from "../headings";
import { GuideMarkdown } from "../ui/GuideMarkdown";
import { GuideNav } from "../ui/GuideNav";

// One guide, rendered. The Markdown is bundled (guideContent.ts), and only the
// two slugs in GUIDES resolve — /help/anything-else is a 404 from the server
// (asserted in guides.spec.ts) and NotFound here. No request-supplied string
// is ever joined onto a path.
// The page title ("<Guide> guide — <app>") is set by the app shell (App.tsx)
// and rendered by the server for a full load.
export default function GuidePage({ slug }: { slug: string }) {
  const guide = findGuide(slug);
  if (!guide) return <NotFound />;

  const content = readGuide(guide);
  const headings = extractHeadings(content);
  const language = getLanguage();

  return (
    <>
      <GuideNav guides={GUIDES} headings={headings} />
      <article className="w-full min-w-0 max-w-[46rem] flex-1 motion-safe:animate-set-fade">
        <header className="mb-7">
          <h1 className="font-heading text-[1.6rem] font-bold leading-tight text-[var(--color-text-primary)]">
            {guide.title}
          </h1>
          <p className="mt-2 text-[0.92rem] leading-[1.6] text-[var(--color-text-secondary)]">
            {guide.blurb}
          </p>
        </header>
        {language !== "en" ? (
          <p
            data-testid="guide-english-notice"
            className="mb-7 rounded-[var(--radius-lg)] border border-[var(--color-border)] px-4 py-3 text-[0.85rem] leading-[1.6] text-[var(--color-text-secondary)]"
          >
            {rich(
              "This guide is in English. You can ask the assistant in {0} in your own language.",
              <Link href="/chat" className="underline underline-offset-2">{tr("Chat")}</Link>,
            )}
          </p>
        ) : null}
        <GuideMarkdown content={content} />
      </article>
    </>
  );
}
