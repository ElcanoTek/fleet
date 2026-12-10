// copyText — the one way the UI writes text to the clipboard (#2001).
//
// navigator.clipboard is missing in an insecure context and in some embedded
// browsers, and writeText rejects when the page lacks focus or the permission
// is denied — a rejected PROMISE, which a try/catch around an un-awaited call
// misses, so call sites kept leaking unhandled rejections or showing "Copied"
// for a copy that never happened. copyText feature-detects, awaits, and never
// rejects: it answers whether the text is now on the clipboard, and a caller
// shows its "Copied" state only on true.
//
// writeText is called synchronously from the caller's event handler (an async
// function runs up to its first await), so the user-gesture requirement some
// browsers place on clipboard writes still holds.

export async function copyText(text: string): Promise<boolean> {
  try {
    const clip = typeof navigator !== "undefined" ? navigator.clipboard : undefined;
    if (!clip || typeof clip.writeText !== "function") return false;
    await clip.writeText(text);
    return true;
  } catch {
    return false;
  }
}

// copyRichText writes both plain text (e.g. raw Markdown) and clean, style-free
// semantic HTML when the browser supports ClipboardItem, falling back to
// copyText(text) when html is null or navigator.clipboard.write is unavailable.
export async function copyRichText(text: string, html: string | null): Promise<boolean> {
  if (!html) return copyText(text);
  try {
    const clip = typeof navigator !== "undefined" ? navigator.clipboard : undefined;
    if (!clip) return false;
    if (typeof clip.write === "function" && typeof ClipboardItem !== "undefined") {
      try {
        await clip.write([
          new ClipboardItem({
            "text/plain": new Blob([text], { type: "text/plain" }),
            "text/html": new Blob([html], { type: "text/html" }),
          }),
        ]);
        return true;
      } catch {
        // Fall back to plain-text writeText below.
      }
    }
    if (typeof clip.writeText !== "function") return false;
    await clip.writeText(text);
    return true;
  } catch {
    return false;
  }
}
