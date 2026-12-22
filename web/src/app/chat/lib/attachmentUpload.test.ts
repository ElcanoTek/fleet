import { afterEach, describe, expect, it, vi } from "vitest";

import {
  __resetSessionExpiryForTests,
  isSessionExpired,
  SessionExpiredError,
} from "@/app/shared/sessionExpiry";
import { findHeldUploads, sha256Hex, uploadFiles } from "./attachmentUpload";

// A scripted XMLHttpRequest: each send() plays the next outcome.
type Outcome = { status: number; body?: string } | "network-error";
let outcomes: Outcome[] = [];
let sends = 0;

class FakeXHR {
  status = 0;
  statusText = "";
  responseText = "";
  upload: { onprogress: ((e: { lengthComputable: boolean; loaded: number; total: number }) => void) | null } = { onprogress: null };
  onload: (() => void) | null = null;
  onerror: (() => void) | null = null;
  ontimeout: (() => void) | null = null;
  open() {}
  send() {
    sends++;
    const o = outcomes.shift();
    queueMicrotask(() => {
      this.upload.onprogress?.({ lengthComputable: true, loaded: 50, total: 100 });
      if (!o || o === "network-error") {
        this.onerror?.();
        return;
      }
      this.status = o.status;
      this.responseText = o.body ?? "";
      this.onload?.();
    });
  }
}

const ok = (names: string[]) => ({
  status: 200,
  body: JSON.stringify({ attachments: names.map((n) => ({ name: n, path: `/u/${n}`, size: 1 })) }),
});

afterEach(() => {
  __resetSessionExpiryForTests();
  vi.unstubAllGlobals();
  outcomes = [];
  sends = 0;
});

describe("uploadFiles", () => {
  it("tries again after a dropped connection and a restarting server, then succeeds", async () => {
    vi.stubGlobal("XMLHttpRequest", FakeXHR);
    outcomes = ["network-error", { status: 502 }, ok(["a.xlsx"])];
    const progress: number[] = [];
    const got = await uploadFiles([{ file: new Blob(["x"]), name: "a.xlsx" }], (f) => progress.push(f), [0, 0, 0]);
    expect(got.map((a) => a.name)).toEqual(["a.xlsx"]);
    expect(sends).toBe(3);
    expect(progress).toContain(0.5);
  });

  it("gives up with a readable message after the last retry", async () => {
    vi.stubGlobal("XMLHttpRequest", FakeXHR);
    outcomes = ["network-error", "network-error", "network-error"];
    await expect(uploadFiles([{ file: new Blob(["x"]), name: "a" }], () => {}, [0, 0])).rejects.toThrow(/interrupted several times/);
    expect(sends).toBe(3);
  });

  it("does not retry the server's considered refusal", async () => {
    vi.stubGlobal("XMLHttpRequest", FakeXHR);
    outcomes = [{ status: 413, body: "too big" }];
    await expect(uploadFiles([{ file: new Blob(["x"]), name: "a" }], () => {}, [0, 0])).rejects.toThrow(/too big/);
    expect(sends).toBe(1);
  });

  it("notifies session expiry and throws a clean error on HTTP 401 without retrying", async () => {
    vi.stubGlobal("XMLHttpRequest", FakeXHR);
    outcomes = [{ status: 401, body: JSON.stringify({ error: "Unauthorized" }) }];
    const err = await uploadFiles([{ file: new Blob(["x"]), name: "report.xlsx" }], () => {}, [0, 0]).catch(
      (e: unknown) => e,
    );
    expect(err).toBeInstanceOf(SessionExpiredError);
    expect((err as Error).message).toBe("Your session has expired. Sign in again to continue.");
    expect((err as Error).message).not.toMatch(/Unauthorized/);
    expect(sends).toBe(1);
    expect(isSessionExpired()).toBe(true);
  });
});

describe("findHeldUploads", () => {
  it("maps the server's answers back to the files, in order", async () => {
    const fetchMock = vi.fn(async (_url: string, init?: RequestInit) => {
      const body = JSON.parse(String(init?.body)) as { files: { name: string }[] };
      expect(body.files.map((f) => f.name)).toEqual(["a.xlsx", "b.csv"]);
      return new Response(JSON.stringify({ attachments: [{ name: "a.xlsx", path: "/u/a", size: 3 }, null] }));
    });
    vi.stubGlobal("fetch", fetchMock);
    const got = await findHeldUploads([
      { file: new Blob(["aaa"]), name: "a.xlsx" },
      { file: new Blob(["bb"]), name: "b.csv" },
    ]);
    expect(got[0]?.path).toBe("/u/a");
    expect(got[1]).toBeNull();
  });

  it("treats non-auth failures as nothing held", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => { throw new TypeError("Failed to fetch"); }));
    expect(await findHeldUploads([{ file: new Blob(["a"]), name: "a" }])).toEqual([null]);
    vi.stubGlobal("fetch", vi.fn(async () => new Response("nope", { status: 404 })));
    expect(await findHeldUploads([{ file: new Blob(["a"]), name: "a" }])).toEqual([null]);
    expect(isSessionExpired()).toBe(false);
  });

  it("notifies session expiry and throws SessionExpiredError on HTTP 401 from /api/attachments/reuse", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () => new Response(JSON.stringify({ error: "Unauthorized" }), { status: 401 })),
    );
    const err = await findHeldUploads([{ file: new Blob(["aaa"]), name: "report.xlsx" }]).catch(
      (e: unknown) => e,
    );
    expect(err).toBeInstanceOf(SessionExpiredError);
    expect(isSessionExpired()).toBe(true);
  });
});

describe("sha256Hex", () => {
  it("hashes the bytes", async () => {
    expect(await sha256Hex(new Blob(["abc"]))).toBe("ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad");
  });
  it("skips an empty file", async () => {
    expect(await sha256Hex(new Blob([]))).toBeNull();
  });
});
