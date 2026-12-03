import { afterEach, describe, expect, it, vi } from "vitest";
import { principalName } from "./principalName";

// principalName (#2105 QA): a key's name goes before its id, a principal that
// no longer exists shows the UI's own translation of the deleted mark — never
// the server's English label — and an id with no name shows as is.
describe("principalName", () => {
  afterEach(() => {
    window.history.replaceState(null, "", "/");
    vi.resetModules();
  });

  it("puts a name before the id and marks a deleted principal", () => {
    expect(principalName("key_1", "key", "ci", false)).toBe("ci · key_1");
    expect(principalName("key_1", "key", undefined, undefined)).toBe("key_1");
    expect(principalName("key_1", "key", "(deleted key)", true)).toBe("(deleted key) · key_1");
    expect(principalName("a@example.com", "account", undefined, undefined)).toBe("a@example.com");
    expect(principalName("a@example.com", "account", "(deleted account)", true)).toBe("(deleted account) · a@example.com");
  });

  it("translates the deleted mark, not a key name that looks like one", async () => {
    window.history.replaceState(null, "", "/?lang=es");
    vi.resetModules();
    const { principalName: es } = await import("./principalName");
    expect(es("key_1", "key", "(deleted key)", true)).toBe("(clave eliminada) · key_1");
    expect(es("a@example.com", "account", "(deleted account)", true)).toBe("(cuenta eliminada) · a@example.com");
    // A live key someone named "(deleted key)" keeps its name as written.
    expect(es("key_2", "key", "(deleted key)", false)).toBe("(deleted key) · key_2");

    window.history.replaceState(null, "", "/?lang=pt");
    vi.resetModules();
    const { principalName: pt } = await import("./principalName");
    expect(pt("key_1", "key", "(deleted key)", true)).toBe("(chave eliminada) · key_1");
    expect(pt("a@example.com", "account", "(deleted account)", true)).toBe("(conta eliminada) · a@example.com");
  });
});
