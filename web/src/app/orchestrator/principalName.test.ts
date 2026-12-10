import { afterEach, describe, expect, it, vi } from "vitest";
import { principalName } from "./principalName";

// principalName (#2105 QA): a key's name goes before its id, a principal
// nothing has now shows the UI's own translation of its mark — never the
// server's English label — and an id with no name shows as is. "Deleted" is
// only for a principal the server knows existed (principal_deleted); one
// nothing says ever existed (principal_missing) has its own mark.
const deleted = { principal_deleted: true };
const missing = { principal_missing: true };

describe("principalName", () => {
  afterEach(() => {
    window.history.replaceState(null, "", "/");
    vi.resetModules();
  });

  it("puts a name before the id and marks a principal nothing has now", () => {
    expect(principalName("key_1", "key", "ci", {})).toBe("ci · key_1");
    expect(principalName("key_1", "key", undefined, {})).toBe("key_1");
    expect(principalName("key_1", "key", "(deleted key)", deleted)).toBe("(deleted key) · key_1");
    expect(principalName("key_1", "key", "(no such key)", missing)).toBe("(no such key) · key_1");
    expect(principalName("a@example.com", "account", undefined, {})).toBe("a@example.com");
    expect(principalName("a@example.com", "account", "(deleted account)", deleted)).toBe("(deleted account) · a@example.com");
    expect(principalName("a@example.com", "account", "(no account)", missing)).toBe("(no account) · a@example.com");
  });

  // #2105 QA: an address that never had an account (a webhook's notify user)
  // was shown as a deleted account. The mark follows the flags, not the
  // label.
  it("never calls a missing principal deleted", () => {
    expect(principalName("hook@example.com", "account", "(deleted account)", missing)).toBe("(no account) · hook@example.com");
    expect(principalName("key_never", "key", "(deleted key)", missing)).toBe("(no such key) · key_never");
  });

  for (const [lang, marks] of [
    ["es", { deletedKey: "(clave eliminada)", missingKey: "(clave inexistente)", deletedAccount: "(cuenta eliminada)", noAccount: "(sin cuenta)" }],
    ["pt", { deletedKey: "(chave eliminada)", missingKey: "(chave inexistente)", deletedAccount: "(conta eliminada)", noAccount: "(sem conta)" }],
  ] as const) {
    it(`${lang}: translates the marks, not a key name that looks like one`, async () => {
      window.history.replaceState(null, "", `/?lang=${lang}`);
      vi.resetModules();
      const { principalName: name } = await import("./principalName");
      expect(name("key_1", "key", "(deleted key)", deleted)).toBe(`${marks.deletedKey} · key_1`);
      expect(name("key_1", "key", "(no such key)", missing)).toBe(`${marks.missingKey} · key_1`);
      expect(name("a@example.com", "account", "(deleted account)", deleted)).toBe(`${marks.deletedAccount} · a@example.com`);
      expect(name("a@example.com", "account", "(no account)", missing)).toBe(`${marks.noAccount} · a@example.com`);
      // A live key someone named "(deleted key)" keeps its name as written.
      expect(name("key_2", "key", "(deleted key)", {})).toBe("(deleted key) · key_2");
    });
  }
});
