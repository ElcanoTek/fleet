import { getLanguage, t } from "./app/lib/i18n";
import { leaveInEnglish, loadedCatalog } from "./app/lib/i18n/catalogs";
import { claimChunkAutoReload, isChunkLoadError } from "./app/shared/chunkReload";

// What a page shows when the app never started: its language's catalog or its
// code did not download (the network dropped, or a deploy replaced the files
// between this page's HTML and its scripts, docs/STALE-CLIENTS.md). The error
// boundary in App.tsx is part of what is missing, so this is the same recovery
// as ErrorScreen.tsx without React: one automatic reload, which fetches the
// current page and its current files, then a card with a Reload button.
export function showBootFailure(root: HTMLElement, error: unknown): void {
  console.error(error);
  if (isChunkLoadError(error) && claimChunkAutoReload()) {
    window.location.reload();
    return;
  }

  // Without its catalog the card can only be in English, and the page says so
  // to a screen reader. The saved language stays: the next load asks for it again.
  if (!loadedCatalog(getLanguage())) {
    leaveInEnglish(getLanguage());
    document.documentElement.lang = "en";
    document.documentElement.dir = "ltr";
  }
  const title = document.createElement("h1");
  title.className = "text-[1.25rem] font-semibold text-[var(--color-text-primary)]";
  title.textContent = t("Something went wrong");

  const body = document.createElement("p");
  body.className = "mt-2 text-[0.875rem] text-[var(--color-text-secondary)]";
  body.textContent = t("This page hit an error. Reloading usually fixes it, and also picks up the latest version of the app if one has been released.");

  const reload = document.createElement("button");
  reload.type = "button";
  reload.className =
    "mt-6 block w-full rounded-[var(--radius-md)] bg-[var(--color-primary-fill)] px-4 py-2.5 text-center text-sm font-medium text-[var(--color-on-primary-fill)] transition enabled:hover:bg-[var(--color-primary-fill-hover)] focus-visible:outline-none focus-visible:shadow-[var(--focus-ring)]";
  reload.textContent = t("Reload");
  reload.addEventListener("click", () => window.location.reload());

  const card = document.createElement("div");
  card.setAttribute("role", "alert");
  card.className =
    "w-full max-w-sm rounded-[var(--radius-xl)] border border-[var(--color-border)] bg-[var(--color-surface-1)] p-6 shadow-[var(--shadow-md)]";
  card.append(title, body, reload);

  const main = document.createElement("main");
  main.className = "flex min-h-screen w-full items-center justify-center bg-[var(--color-bg)] px-6";
  main.append(card);
  root.replaceChildren(main);
}
