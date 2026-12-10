/** ZoneName is an IANA time zone that may break after each slash, so a long
 *  one ("America/Argentina/Buenos_Aires") wraps in a narrow column instead of
 *  widening it or running past its edge. Each piece ("America/",
 *  "Argentina/", "Buenos_Aires") is an inline block: a line may break between
 *  two of them where its text may wrap, and not under `white-space: nowrap`.
 *  Its text, read aloud or copied, is the zone unchanged, with nothing added
 *  between the pieces (a <wbr> breaks in Chromium even under nowrap, and a
 *  zero-width space would be copied into a zone a person pastes elsewhere).
 *  Text with no slash renders as it is. */
export function ZoneName({ zone }: { zone: string }) {
  const pieces = zone
    .split("/")
    .map((seg, i, all) => (i < all.length - 1 ? `${seg}/` : seg))
    .filter(Boolean);
  if (pieces.length < 2) return <>{zone}</>;
  return (
    <>
      {pieces.map((piece, i) => (
        <span key={i} className="inline-block">
          {piece}
        </span>
      ))}
    </>
  );
}
