import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { act, renderHook } from "@testing-library/react";
import { setBootstrapForTest } from "@/app/lib/bootstrap";
import {
  __resetSessionExpiryForTests,
  clearSessionExpired,
  notifySessionExpired,
} from "@/app/shared/sessionExpiry";
import { usePerConvComposerState } from "./usePerConvComposerState";
import type { PendingAttachment } from "./ChatChips";

// These tests pin the behavior-preserving contract of the per-conversation
// composer state extracted from ChatExperience in #401: key-scoped reads,
// dispatch-compatible setters that capture the key at render time, the
// delete-on-empty slot optimization, and the atomic pending→real
// promotion. The component relied on all of these; the extraction must not
// drift from them.

const att = (clientId: string): PendingAttachment =>
  ({ clientId, name: `${clientId}.txt`, size: 1 }) as unknown as PendingAttachment;

describe("usePerConvComposerState", () => {
  it("defaults to empty values for an unseen key", () => {
    const { result } = renderHook(() => usePerConvComposerState("a"));
    expect(result.current.prompt).toBe("");
    expect(result.current.pendingAttachments).toEqual([]);
    expect(result.current.attachmentError).toBe(null);
    expect(result.current.isUploadingAttachments).toBe(false);
  });

  it("current-key setters write to (and clear) the active slot", () => {
    const { result } = renderHook(() => usePerConvComposerState("a"));

    act(() => result.current.setPrompt("hello"));
    expect(result.current.prompt).toBe("hello");

    // Functional updater form is supported (Dispatch compatibility).
    act(() => result.current.setPrompt((prev) => prev + " world"));
    expect(result.current.prompt).toBe("hello world");

    // Setting back to empty deletes the key from the backing map.
    act(() => result.current.setPrompt(""));
    expect(result.current.prompt).toBe("");
    expect(result.current.promptByConv.has("a")).toBe(false);
  });

  it("isolates state per conversation key", () => {
    const { result, rerender } = renderHook(
      ({ key }) => usePerConvComposerState(key),
      { initialProps: { key: "a" } },
    );
    act(() => result.current.setPrompt("draft-a"));

    rerender({ key: "b" });
    expect(result.current.prompt).toBe("");
    act(() => result.current.setPrompt("draft-b"));

    rerender({ key: "a" });
    expect(result.current.prompt).toBe("draft-a");
  });

  it("a setter from an older render still targets that render's key", () => {
    // This is the load-bearing closure-capture guarantee: an async submit
    // launched in conv A must keep writing to A even after the user has
    // navigated to B. The setter captures currentConvKey at render time.
    const { result, rerender } = renderHook(
      ({ key }) => usePerConvComposerState(key),
      { initialProps: { key: "a" } },
    );
    const setPromptFromA = result.current.setPrompt;

    rerender({ key: "b" });
    act(() => setPromptFromA("written-by-A's-setter"));

    expect(result.current.promptByConv.get("a")).toBe("written-by-A's-setter");
    expect(result.current.prompt).toBe(""); // current key is "b", untouched
  });

  it("explicit-key setters and getPendingAttachmentsForKey target any slot", () => {
    const { result } = renderHook(() => usePerConvComposerState("a"));

    act(() => {
      result.current.setPromptForKey("other", "x");
      result.current.setPendingAttachmentsForKey("other", [att("f1")]);
      result.current.setAttachmentErrorForKey("other", "boom");
    });

    expect(result.current.promptByConv.get("other")).toBe("x");
    expect(result.current.getPendingAttachmentsForKey("other")).toHaveLength(1);
    expect(result.current.attachmentErrorByConv.get("other")).toBe("boom");

    // Clearing to the empty value removes the key (the map stays sparse).
    act(() => {
      result.current.setPromptForKey("other", "");
      result.current.setPendingAttachmentsForKey("other", []);
      result.current.setAttachmentErrorForKey("other", null);
    });
    expect(result.current.promptByConv.has("other")).toBe(false);
    expect(result.current.pendingAttachmentsByConv.has("other")).toBe(false);
    expect(result.current.attachmentErrorByConv.has("other")).toBe(false);
  });

  it("markConvUploading / markConvUploadDone toggle the per-key flag", () => {
    const { result, rerender } = renderHook(
      ({ key }) => usePerConvComposerState(key),
      { initialProps: { key: "a" } },
    );
    act(() => result.current.markConvUploading("a"));
    expect(result.current.isUploadingAttachments).toBe(true);

    rerender({ key: "b" });
    expect(result.current.isUploadingAttachments).toBe(false); // scoped to "a"

    rerender({ key: "a" });
    act(() => result.current.markConvUploadDone("a"));
    expect(result.current.isUploadingAttachments).toBe(false);
  });

  it("promoteComposerKey moves every slot from the pending key to the real id", () => {
    const { result, rerender } = renderHook(
      ({ key }) => usePerConvComposerState(key),
      { initialProps: { key: "__pending__:1" } },
    );

    act(() => {
      result.current.setPrompt("carry me");
      result.current.setPendingAttachments([att("f1")]);
      result.current.setAttachmentError("err");
      result.current.markConvUploading("__pending__:1");
    });

    act(() => result.current.promoteComposerKey("__pending__:1", "real-id"));

    // Old key is fully drained.
    expect(result.current.promptByConv.has("__pending__:1")).toBe(false);
    expect(result.current.pendingAttachmentsByConv.has("__pending__:1")).toBe(false);
    expect(result.current.attachmentErrorByConv.has("__pending__:1")).toBe(false);

    // Values landed on the real id.
    rerender({ key: "real-id" });
    expect(result.current.prompt).toBe("carry me");
    expect(result.current.pendingAttachments).toHaveLength(1);
    expect(result.current.attachmentError).toBe("err");
    expect(result.current.isUploadingAttachments).toBe(true);
  });

  it("promoteComposerKey is a no-op for an empty draft (matches inline behavior)", () => {
    const { result } = renderHook(() => usePerConvComposerState("a"));
    act(() => result.current.promoteComposerKey("__pending__:9", "real"));
    expect(result.current.promptByConv.size).toBe(0);
    expect(result.current.pendingAttachmentsByConv.size).toBe(0);
    expect(result.current.attachmentErrorByConv.size).toBe(0);
  });

  it("a conversation key of __proto__ stays an ordinary slot", () => {
    // The conv key is server-supplied, so it is remote input used as a
    // lookup key — the reason the slots are Maps rather than objects
    // (CodeQL js/remote-property-injection). A Map entry named
    // "__proto__" is just an entry: it must not touch Object.prototype,
    // and it must not leak into an unrelated conversation's slot.
    const { result, rerender } = renderHook(
      ({ key }) => usePerConvComposerState(key),
      { initialProps: { key: "__proto__" } },
    );

    act(() => result.current.setPrompt("polluted"));
    expect(result.current.prompt).toBe("polluted");
    expect(result.current.promptByConv.get("__proto__")).toBe("polluted");
    expect(({} as Record<string, unknown>).polluted).toBeUndefined();

    // A different conversation is unaffected by the poisoned key.
    rerender({ key: "b" });
    expect(result.current.prompt).toBe("");
  });
});

describe("draft recovery across a same-tab sign-in", () => {
  const signedInAs = (email: string) => setBootstrapForTest({ session: { email } });
  // The full-page navigation: React state and module state are gone, only
  // sessionStorage is left, and the new page is rendered for `email`.
  const reloadAs = (email: string) => {
    __resetSessionExpiryForTests();
    signedInAs(email);
  };

  beforeEach(() => {
    window.sessionStorage.clear();
    __resetSessionExpiryForTests();
    signedInAs("alice@example.com");
  });
  afterEach(() => {
    window.sessionStorage.clear();
    __resetSessionExpiryForTests();
    setBootstrapForTest(null);
  });

  it("stores drafts only once the session expires, and restores them once", () => {
    const first = renderHook(({ key }) => usePerConvComposerState(key), {
      initialProps: { key: "conv-b" },
    });
    act(() => first.result.current.setPrompt("draft b"));
    first.rerender({ key: "conv-a" });
    act(() => first.result.current.setPrompt("draft a"));
    expect(window.sessionStorage).toHaveLength(0);

    act(() => notifySessionExpired());
    // A refused send gives its text back after the expiry was noticed.
    act(() => first.result.current.setPrompt("draft a, given back"));
    expect(window.sessionStorage).toHaveLength(1);
    first.unmount();

    reloadAs("alice@example.com");
    const second = renderHook(() => usePerConvComposerState("conv-a"));
    expect(second.result.current.prompt).toBe("draft a, given back");
    expect(second.result.current.promptByConv.get("conv-b")).toBe("draft b");
    expect(second.result.current.recoveredConvKey).toBe("conv-a");
    expect(window.sessionStorage).toHaveLength(0);
    second.unmount();

    const third = renderHook(() => usePerConvComposerState("conv-a"));
    expect(third.result.current.prompt).toBe("");
    expect(third.result.current.recoveredConvKey).toBeNull();
  });

  it("keeps a not-yet-created chat's draft as the new-chat draft", () => {
    const first = renderHook(() => usePerConvComposerState("__pending__:3"));
    act(() => first.result.current.setPrompt("brand new"));
    act(() => notifySessionExpired());
    first.unmount();

    reloadAs("alice@example.com");
    const { result } = renderHook(() => usePerConvComposerState("__pending__"));
    expect(result.current.prompt).toBe("brand new");
    expect(result.current.recoveredConvKey).toBe("__pending__");
  });

  it("never shows one account's draft to another, and drops it", () => {
    const first = renderHook(() => usePerConvComposerState("conv-a"));
    act(() => first.result.current.setPrompt("alice's words"));
    act(() => notifySessionExpired());
    first.unmount();

    reloadAs("bob@example.com");
    const { result } = renderHook(() => usePerConvComposerState("conv-a"));
    expect(result.current.prompt).toBe("");
    expect(window.sessionStorage).toHaveLength(0);
  });

  it("recovering in place keeps text and attached files, and clears the stored copy", () => {
    const { result } = renderHook(() => usePerConvComposerState("conv-a"));
    act(() => {
      result.current.setPrompt("still here");
      result.current.setPendingAttachments([att("f1")]);
    });
    act(() => notifySessionExpired());
    expect(window.sessionStorage).toHaveLength(1);

    act(() => clearSessionExpired());
    expect(result.current.prompt).toBe("still here");
    expect(result.current.pendingAttachments).toHaveLength(1);
    expect(window.sessionStorage).toHaveLength(0);
  });
});
