import { afterEach, describe, expect, it, vi } from "vitest";
import { copyRichText, copyText } from "./clipboard";

const original = Object.getOwnPropertyDescriptor(navigator, "clipboard");
const originalClipboardItem = Object.getOwnPropertyDescriptor(globalThis, "ClipboardItem");

function setClipboard(value: unknown) {
  Object.defineProperty(navigator, "clipboard", { value, configurable: true });
}

afterEach(() => {
  if (original) Object.defineProperty(navigator, "clipboard", original);
  else delete (navigator as { clipboard?: unknown }).clipboard;
  if (originalClipboardItem) Object.defineProperty(globalThis, "ClipboardItem", originalClipboardItem);
  else delete (globalThis as { ClipboardItem?: unknown }).ClipboardItem;
});

describe("copyText", () => {
  it("writes the text and answers true", async () => {
    const writeText = vi.fn(async () => {});
    setClipboard({ writeText });
    await expect(copyText("hello")).resolves.toBe(true);
    expect(writeText).toHaveBeenCalledWith("hello");
  });

  it("answers false, never rejecting, when the write is refused", async () => {
    setClipboard({ writeText: vi.fn(async () => Promise.reject(new DOMException("denied", "NotAllowedError"))) });
    await expect(copyText("x")).resolves.toBe(false);
  });

  it("answers false when writeText throws synchronously", async () => {
    setClipboard({
      writeText: () => {
        throw new Error("boom");
      },
    });
    await expect(copyText("x")).resolves.toBe(false);
  });

  it("answers false when there is no clipboard", async () => {
    setClipboard(undefined);
    await expect(copyText("x")).resolves.toBe(false);
    setClipboard({});
    await expect(copyText("x")).resolves.toBe(false);
  });

  it("calls writeText synchronously, inside the user gesture", () => {
    const writeText = vi.fn(async () => {});
    setClipboard({ writeText });
    void copyText("now");
    expect(writeText).toHaveBeenCalledTimes(1);
  });
});

describe("copyRichText", () => {
  it("writes both text/plain and text/html via ClipboardItem when supported", async () => {
    const captured: Record<string, Blob>[] = [];
    class FakeClipboardItem {
      data: Record<string, Blob>;
      constructor(data: Record<string, Blob>) {
        this.data = data;
        captured.push(data);
      }
    }
    Object.defineProperty(globalThis, "ClipboardItem", {
      value: FakeClipboardItem,
      configurable: true,
    });
    const write = vi.fn(async () => {});
    const writeText = vi.fn(async () => {});
    setClipboard({ write, writeText });

    await expect(copyRichText("**Bold**", "<p><strong>Bold</strong></p>")).resolves.toBe(true);
    expect(write).toHaveBeenCalledTimes(1);
    expect(writeText).not.toHaveBeenCalled();
    expect(Object.keys(captured[0]).sort()).toEqual(["text/html", "text/plain"]);
  });

  it("uses writeText directly when html is null", async () => {
    const write = vi.fn(async () => {});
    const writeText = vi.fn(async () => {});
    setClipboard({ write, writeText });

    await expect(copyRichText("Plain text", null)).resolves.toBe(true);
    expect(write).not.toHaveBeenCalled();
    expect(writeText).toHaveBeenCalledWith("Plain text");
  });

  it("falls back to writeText when clipboard.write is unavailable or rejects", async () => {
    class FakeClipboardItem {
      constructor(public data: Record<string, Blob>) {}
    }
    Object.defineProperty(globalThis, "ClipboardItem", {
      value: FakeClipboardItem,
      configurable: true,
    });
    const write = vi.fn(async () => Promise.reject(new Error("unsupported")));
    const writeText = vi.fn(async () => {});
    setClipboard({ write, writeText });

    await expect(copyRichText("Fallback", "<p>Fallback</p>")).resolves.toBe(true);
    expect(write).toHaveBeenCalledTimes(1);
    expect(writeText).toHaveBeenCalledWith("Fallback");
  });
});
