import { t as tr } from "@/app/lib/i18n";
// ConnectorReauthCard — a connector refused the user's sign-in during this
// reply and it could not be renewed (docs/MS365-MCP.md). Everything on it comes
// from the server's connector.reauth_required event, never from the model's
// text, and the button is there only for the connection's owner.

import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import type { ConnectorReauth } from "./history";

// The one destination the card may have. The server writes it; checking the
// shape here keeps a card from ever leading off this site.
const RECONNECT_PATH = /^\/settings\/connections\?reconnect=[\w%.~-]+$/;

export function parseConnectorReauth(payload: unknown): ConnectorReauth | null {
  const p = payload as { id?: unknown; connector?: unknown; shared?: unknown; can_reconnect?: unknown; reconnect_path?: unknown };
  if (typeof p.id !== "string" || !p.id || typeof p.connector !== "string" || !p.connector) return null;
  const path = p.reconnect_path;
  return {
    id: p.id,
    connector: p.connector,
    shared: p.shared === true,
    reconnectPath: p.can_reconnect === true && typeof path === "string" && RECONNECT_PATH.test(path) ? path : undefined,
  };
}

export function ConnectorReauthCard({ card, onDismiss }: { card: ConnectorReauth; onDismiss: () => void }) {
  if (card.dismissed) return null;
  // never-one: {0} is a connector's name, not a count.
  const ownTitle = tr("{0} needs you to sign in again", [card.connector]);
  // never-one: {0} is a connector's name, not a count.
  const sharedTitle = tr("The shared {0} connection needs its owner to sign in again", [card.connector]);
  return (
    <Alert variant="warning" data-testid="connector-reauth">
      <AlertTitle className="line-clamp-none">{card.shared ? sharedTitle : ownTitle}</AlertTitle>
      <AlertDescription>
        <p>
          {card.shared
            ? tr("Only the owner can reconnect it. Ask them to sign in again, or connect your own account in Settings → Connections.")
            : tr("It no longer accepts your sign-in, so this reply could not use it. Reconnect, then ask again.")}
        </p>
        <div className="mt-2 flex flex-wrap items-center gap-2">
          {card.reconnectPath ? (
            <Button asChild size="sm">
              {/* A new tab, so the chat and its draft stay where they are. */}
              <a href={card.reconnectPath} target="_blank" rel="noopener">
                {tr("Reconnect {0}", [card.connector])}
              </a>
            </Button>
          ) : null}
          <Button size="sm" variant="ghost" onClick={onDismiss}>
            {tr("Dismiss")}
          </Button>
        </div>
      </AlertDescription>
    </Alert>
  );
}
