// The SPA entry. The Go server (internal/webui) serves index.html with the
// page's metadata and a bootstrap JSON already rendered in; this loads the
// page's language, then mounts the app on top of it (start.tsx).
//
// Import nothing here that translates text as it loads: only what runs after
// loadCatalog has a language to translate to. Keep it small too, because the
// catalog's download starts only once this script runs
// (tools/startup-budget.ts holds it to a budget).
import "./app/fonts/fonts.css";
import "./app/globals.css";
import { getLanguage, languageDir, rememberLanguage } from "./app/lib/i18n";
import { loadCatalog } from "./app/lib/i18n/catalogs";
import { updateNotificationLanguage } from "./app/lib/i18n/notifications";
import { showBootFailure } from "./bootFailure";

document.documentElement.lang = getLanguage();
document.documentElement.dir = languageDir(getLanguage());
rememberLanguage(getLanguage());
void updateNotificationLanguage();

// Not a top-level await: the app's chunk imports this one for the i18n
// module, and would wait for it to finish while it waits for the app.
async function boot(root: HTMLElement): Promise<void> {
  await loadCatalog(getLanguage());
  const { start } = await import("./start");
  start(root);
}

const root = document.getElementById("root");
if (root) boot(root).catch((error: unknown) => showBootFailure(root, error));
