// Sending the composer's attachments to the server.
//
// Two things make a large file survive a slow or unreliable link (a 43 MB
// workbook took two minutes from Choozle's team and sometimes ended in
// "Failed to fetch", 2026-12-04):
//
//   1. A file this user already uploaded is not sent again. Each file's
//      SHA-256 goes to POST /api/attachments/reuse first; the server answers
//      with a fresh attachment for every file it already holds for this user
//      (internal/httpapi/attachments_reuse.go) and null for the rest.
//   2. What still has to be sent goes up with progress, and is tried again
//      when the connection drops or the server is briefly away (a restart
//      answers 502/503/504) instead of failing on the first blip.

import { localizeError } from "@/app/lib/i18n/errors";
import { t as tr } from "@/app/lib/i18n";
import { notifySessionExpired, SessionExpiredError } from "@/app/shared/sessionExpiry";

// Server-trusted attachment metadata returned by POST /api/attachments.
export type UploadedAttachment = {
  name: string;
  path: string;
  size: number;
  mime?: string;
};

// Above this a file is not hashed (it would be read whole into memory); it is
// simply uploaded.
const MAX_HASH_BYTES = 512 * 1024 * 1024;

// Waits before each retry of a failed upload; its length is the number of
// retries.
export const UPLOAD_RETRY_DELAYS_MS = [2_000, 5_000, 10_000];

// sha256Hex is the file's lowercase hex SHA-256, or null when it cannot be
// computed here (no Web Crypto, a file too big to hash, a read error).
export async function sha256Hex(file: Blob): Promise<string | null> {
  if (file.size === 0 || file.size > MAX_HASH_BYTES) return null;
  const subtle = globalThis.crypto?.subtle;
  if (!subtle) return null;
  try {
    const digest = await subtle.digest("SHA-256", await file.arrayBuffer());
    return Array.from(new Uint8Array(digest), (b) => b.toString(16).padStart(2, "0")).join("");
  } catch {
    return null;
  }
}

// findHeldUploads asks the server which files it already holds for this user.
// The result has one entry per file, in order: the attachment to use, or null
// to upload it. Non-auth failures mean "upload everything", never an error;
// HTTP 401 notifies session expiry and throws SessionExpiredError so the caller
// does not silently fall through to a doomed multipart upload.
export async function findHeldUploads(
  files: { file: Blob; name: string }[],
): Promise<(UploadedAttachment | null)[]> {
  const none = files.map(() => null);
  const sums: (string | null)[] = [];
  for (const f of files) sums.push(await sha256Hex(f.file));
  const asked = files.flatMap((f, i) => {
    const sum = sums[i];
    // The type FormData would put on this file's part, which is what a fresh
    // upload's MIME comes from.
    const mime = f.file.type || "application/octet-stream";
    return sum ? [{ index: i, sha256: sum, name: f.name, size: f.file.size, mime }] : [];
  });
  if (asked.length === 0) return none;
  try {
    const res = await fetch("/api/attachments/reuse", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ files: asked.map(({ sha256, name, size, mime }) => ({ sha256, name, size, mime })) }),
    });
    if (res.status === 401) {
      notifySessionExpired();
      throw new SessionExpiredError();
    }
    if (!res.ok) return none;
    const data = (await res.json()) as { attachments?: (UploadedAttachment | null)[] };
    const got = data.attachments ?? [];
    if (got.length !== asked.length) return none;
    const out: (UploadedAttachment | null)[] = [...none];
    asked.forEach((a, k) => {
      out[a.index] = got[k] ?? null;
    });
    return out;
  } catch (err) {
    if (err instanceof SessionExpiredError) throw err;
    return none;
  }
}

type AttemptResult =
  | { kind: "ok"; attachments: UploadedAttachment[] }
  | { kind: "retry" }
  | { kind: "unauthorized" }
  | { kind: "fail"; message: string };

// Status codes worth another try: the server is restarting or its proxy
// could not reach it. Anything else is the server's considered answer.
const RETRYABLE_STATUS = new Set([502, 503, 504]);

function uploadOnce(form: FormData, onProgress: (fraction: number) => void): Promise<AttemptResult> {
  return new Promise((resolve) => {
    // XMLHttpRequest, not fetch: fetch reports no upload progress.
    const xhr = new XMLHttpRequest();
    xhr.open("POST", "/api/attachments");
    xhr.upload.onprogress = (e) => {
      if (e.lengthComputable && e.total > 0) onProgress(e.loaded / e.total);
    };
    xhr.onload = () => {
      if (xhr.status >= 200 && xhr.status < 300) {
        try {
          const data = JSON.parse(xhr.responseText) as { attachments?: UploadedAttachment[] };
          resolve({ kind: "ok", attachments: data.attachments ?? [] });
        } catch {
          resolve({ kind: "fail", message: tr("Attachment upload failed: {0}", [xhr.statusText || String(xhr.status)]) });
        }
        return;
      }
      if (xhr.status === 401) {
        notifySessionExpired();
        resolve({ kind: "unauthorized" });
        return;
      }
      if (RETRYABLE_STATUS.has(xhr.status)) {
        resolve({ kind: "retry" });
        return;
      }
      const reason = (xhr.responseText ?? "").trim();
      resolve({
        kind: "fail",
        message: tr("Attachment upload failed: {0}", [
          reason && !reason.startsWith("<") ? localizeError(reason) : xhr.statusText || String(xhr.status),
        ]),
      });
    };
    // The connection dropped before any answer: what fetch reports as
    // "Failed to fetch".
    xhr.onerror = () => resolve({ kind: "retry" });
    xhr.ontimeout = () => resolve({ kind: "retry" });
    xhr.send(form);
  });
}

const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

// uploadFiles sends files in one multipart request, reporting progress as a
// fraction of the bytes sent, and tries again after a dropped connection or a
// restarting server. It resolves with the server's attachments in file order
// or throws an Error whose message is ready to show.
export async function uploadFiles(
  files: { file: Blob; name: string }[],
  onProgress: (fraction: number) => void,
  retryDelaysMs: number[] = UPLOAD_RETRY_DELAYS_MS,
): Promise<UploadedAttachment[]> {
  for (let attempt = 0; ; attempt++) {
    const form = new FormData();
    for (const f of files) form.append("files", f.file, f.name);
    onProgress(0);
    const result = await uploadOnce(form, onProgress);
    if (result.kind === "ok") {
      if (result.attachments.length === 0) {
        throw new Error(tr("Server accepted upload but returned no attachments."));
      }
      return result.attachments;
    }
    if (result.kind === "unauthorized") throw new SessionExpiredError();
    if (result.kind === "fail") throw new Error(result.message);
    if (attempt >= retryDelaysMs.length) {
      throw new Error(tr("The upload was interrupted several times. Check your connection, then send again."));
    }
    await sleep(retryDelaysMs[attempt]);
  }
}
