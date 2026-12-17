import { t as tr } from "@/app/lib/i18n";
import { useRef, useState } from "react";
import { Menu } from "@/app/shared/ui/Menu";
import { KebabButton } from "@/app/chat/ui/sidebar/rowMenus";
import { KeepAtTopItem, StartPageItem } from "./SidebarMenuItems";
import type { SidebarItem } from "./layout";
import { useCanCustomize } from "./useCanCustomize";

// The short ⋯ menu of a row kept at the top of the sidebar, for when the page
// has no fuller menu for it (docs/SIDEBAR.md): a page or a background task
// kept there, a chat that is archived or not loaded, or any row on a page
// other than Chat. It holds the two things the person did to put it there,
// so either can be undone from the row itself: Remove from the top and Set
// as (or Remove as) start page. A Viewer, who cannot change the sidebar,
// gets no menu.
export function TopItemMenu({ item, title }: { item: SidebarItem; title: string }) {
  const [open, setOpen] = useState(false);
  const anchorRef = useRef<HTMLButtonElement | null>(null);
  const canCustomize = useCanCustomize();
  if (!canCustomize || item.kind === "builtin" || !item.ref) return null;
  const close = () => setOpen(false);
  const target = { kind: item.kind, ref: item.ref, title };
  return (
    <>
      <KebabButton
        open={open}
        label={tr("Options for {0}", [title])}
        anchorRef={anchorRef}
        testId="top-item-options"
        onToggle={() => setOpen((o) => !o)}
      />
      <Menu
        open={open}
        onClose={close}
        anchorRef={anchorRef}
        placement="bottom-end"
        label={tr("Options for {0}", [title])}
        className="min-w-[13rem]"
      >
        <KeepAtTopItem target={target} onDone={close} />
        <StartPageItem target={target} onDone={close} />
      </Menu>
    </>
  );
}
