import { BreakAfter } from "./BreakAfter";

/** ZoneName is an IANA time zone that may break after each slash, so a long
 *  one ("America/Argentina/Buenos_Aires") wraps in a narrow column instead of
 *  widening it or running past its edge; it keeps to one line under
 *  `white-space: nowrap`. Read aloud or copied, it is the zone as it is
 *  (BreakAfter says how). Text with no slash renders as it is. */
export function ZoneName({ zone }: { zone: string }) {
  return <BreakAfter text={zone} separator="/" />;
}
