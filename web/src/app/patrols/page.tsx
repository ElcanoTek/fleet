import { t as tr } from "@/app/lib/i18n";
// The Patrols page (/patrols, docs/SIDEBAR.md): where the sidebar's Patrols
// row leads. It used to open a menu; a person with more than a few patrols
// needs a page — every patrol they set up and the ones shared with them, each
// with its schedule, its last runs and its controls, and a way to start one.
//
// Same chrome as every other page: the one sidebar (AppSidebar) and a
// PageTopBar, here with what the page is for and its one primary action.

import { useState } from "react";
import { AppSidebar } from "@/app/shared/sidebar/AppSidebar";
import { useCustomizeAccess } from "@/app/shared/sidebar/useCanCustomize";
import { useRailCollapse } from "@/app/shared/ui/NavRail";
import { PageTopBar, TopBarButton } from "@/app/shared/ui/PageTopBar";
import { PatrolsView } from "./PatrolsView";

export default function PatrolsPage() {
  const [sidebarOpen, setSidebarOpen] = useState(false);
  const [adding, setAdding] = useState(false);
  const collapse = useRailCollapse();
  // A read-only Viewer's changes are all refused by the server (the `mutate`
  // gate), so the page offers them none. Only a confirmed Viewer loses the
  // controls: a role still being read, or one that could not be, keeps them.
  const canWrite = useCustomizeAccess().account !== "viewer";

  return (
    <div className="grid h-[100dvh] grid-cols-[minmax(0,1fr)] overflow-hidden text-[var(--color-text-primary)] sm:grid-cols-[auto_minmax(0,1fr)]">
      <AppSidebar activeView="patrols" sidebarOpen={sidebarOpen} setSidebarOpen={setSidebarOpen} collapse={collapse} />
      {/* min-h-0 + overflow-hidden keep this grid item at the track height so
          <main> owns the scroll and the topbar stays put — the same main/view
          split every other surface uses. */}
      <div className="flex min-h-0 min-w-0 flex-col overflow-hidden">
        <PageTopBar
          title={tr("Patrols")}
          subtitle={tr("Chats that check in on a schedule, with their history, workspace files and enabled connectors.")}
          icon="sparkles"
          onMenu={() => setSidebarOpen(true)}
          actions={!canWrite ? null : (
            <TopBarButton
              icon="plus"
              label={tr("New patrol")}
              data-testid="patrols-new"
              aria-expanded={adding}
              onClick={() => setAdding(true)}
            />
          )}
        />
        <main className="min-h-0 flex-1 overflow-y-auto [scrollbar-gutter:stable]">
          <PatrolsView adding={adding} setAdding={setAdding} canWrite={canWrite} />
        </main>
      </div>
    </div>
  );
}
