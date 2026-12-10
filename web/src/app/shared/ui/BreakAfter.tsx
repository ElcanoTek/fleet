import { Fragment } from "react";

/** BreakAfter is text that may wrap after each `separator`, and only there:
 *  a zone after a slash ("America/" "Argentina/" "Buenos_Aires", ZoneName), a
 *  status shown as its name after an underscore ("paused_" "awaiting_"
 *  "input"). So it wraps in a narrow column instead of widening it or running
 *  past its edge, and keeps to one line under `white-space: nowrap`.
 *
 *  Each break is an empty, aria-hidden span whose ::before is a zero-width
 *  space (.break-mark in globals.css): generated text, so the text is read
 *  aloud, copied and found as it is, and its textContent is unchanged
 *  (checked in Chromium: the cell's accessible name and what a Ctrl+C puts
 *  on the clipboard). What this replaced failed one of those: a piece in an
 *  inline block of its own (as ZoneName had) and a <wbr> were each read with
 *  a space after them ("paused_ awaiting_ input"), and a <wbr> also breaks
 *  under nowrap in Chromium; a zero-width space in the text is copied into a
 *  zone a person pastes elsewhere. Text with no separator renders as it is. */
export function BreakAfter({ text, separator }: { text: string; separator: string }) {
  const pieces = text
    .split(separator)
    .map((piece, i, all) => (i < all.length - 1 ? `${piece}${separator}` : piece))
    .filter(Boolean);
  if (pieces.length < 2) return <>{text}</>;
  return (
    <>
      {pieces.map((piece, i) => (
        <Fragment key={i}>
          {i > 0 ? <span className="break-mark" aria-hidden="true" /> : null}
          {piece}
        </Fragment>
      ))}
    </>
  );
}
