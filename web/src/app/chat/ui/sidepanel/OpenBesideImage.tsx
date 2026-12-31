import { useContext, type ReactNode } from "react";
import { t as tr } from "@/app/lib/i18n";
import { InsideLinkContext, SidePanelContext } from "./context";

/**
 * A picture in a reply, which a click opens in the side panel
 * (docs/SIDE-PANEL.md). Just the picture where there is no panel, and inside a
 * link, where the click is the link's.
 */
export function OpenBesideImage({ url, name, children }: { url: string; name: string; children: ReactNode }) {
  const sidePanel = useContext(SidePanelContext);
  const insideLink = useContext(InsideLinkContext);
  if (!sidePanel || insideLink || !sidePanel.canOpenFile(url)) return <>{children}</>;
  const label = tr("Open {0} in the side panel", [name]);
  return (
    <button
      type="button"
      aria-label={label}
      title={label}
      data-testid="image-open-beside"
      className="block max-w-full cursor-zoom-in rounded-[0.5rem] text-start focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)]"
      onClick={() => sidePanel.openFile(url)}
    >
      {children}
    </button>
  );
}
