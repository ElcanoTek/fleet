import { t as tr } from "@/app/lib/i18n";

// The server ends a block of text it had to shorten on an approval card with
// this marker, in English (approval_summary.go cardTruncatedMarker), so the
// approver knows the card is not showing all of it.
const SERVER_TRUNCATED_MARKER = "… [shortened on this card]";

/** cardText is a card's block of server text with the shortening marker in the reader's language. */
export function cardText(text: string): string {
  return text.endsWith(SERVER_TRUNCATED_MARKER)
    ? text.slice(0, -SERVER_TRUNCATED_MARKER.length) + tr("… [shortened on this card]")
    : text;
}
