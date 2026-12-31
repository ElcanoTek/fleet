import { useEffect, useRef, useState } from "react";

/** The most of a file the panel reads. The download is always the whole file. */
export const MAX_FILE_BYTES = 10 * 1024 * 1024;

export type WorkspaceFile =
  | { state: "loading" }
  | { state: "failed" }
  /** version counts the times its content changed while it was open. */
  | { state: "ready"; bytes: Uint8Array<ArrayBuffer>; complete: boolean; version: number };

export async function readUpTo(res: Response, limit: number) {
  if (!res.body) {
    const all = new Uint8Array(await res.arrayBuffer());
    return { bytes: all.slice(0, limit), complete: all.length <= limit };
  }
  const reader = res.body.getReader();
  const chunks: Uint8Array[] = [];
  let size = 0;
  let complete = true;
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    chunks.push(value);
    size += value.length;
    if (size > limit) {
      complete = false;
      void reader.cancel().catch(() => {});
      break;
    }
  }
  const bytes = new Uint8Array(size);
  let at = 0;
  for (const c of chunks) {
    bytes.set(c, at);
    at += c.length;
  }
  return { bytes: complete ? bytes : bytes.slice(0, limit), complete };
}

function sameBytes(a: Uint8Array, b: Uint8Array): boolean {
  return a.length === b.length && a.every((x, i) => x === b[i]);
}

/**
 * Reads a workspace file, and reads it again whenever `revision` changes: the
 * assistant overwrites a file under its own name, and nothing announces it
 * (docs/SHARED-FILES.md). What is on screen stays until the new content is
 * there, and stays if it cannot be read again.
 */
export function useWorkspaceFile(url: string, revision: string): WorkspaceFile {
  const [file, setFile] = useState<WorkspaceFile>({ state: "loading" });
  const shownUrl = useRef(url);
  useEffect(() => {
    if (shownUrl.current !== url) {
      shownUrl.current = url;
      setFile({ state: "loading" });
    }
    const abort = new AbortController();
    void (async () => {
      try {
        const res = await fetch(url, { cache: "no-cache", signal: abort.signal });
        if (!res.ok) throw new Error(String(res.status));
        const next = await readUpTo(res, MAX_FILE_BYTES);
        if (abort.signal.aborted) return;
        setFile((shown) => {
          if (shown.state !== "ready") return { state: "ready", ...next, version: 0 };
          if (shown.complete === next.complete && sameBytes(shown.bytes, next.bytes)) return shown;
          return { state: "ready", ...next, version: shown.version + 1 };
        });
      } catch {
        if (!abort.signal.aborted) setFile((shown) => (shown.state === "ready" ? shown : { state: "failed" }));
      }
    })();
    return () => abort.abort();
  }, [url, revision]);
  return file;
}
