import { afterEach, describe, expect, it, vi } from "vitest";
import { bulkDeleteStopsRepliesText, deleteStopsReplyText } from "./chatDeleteReplies";

// A delete confirm says that a reply still being written in the chat stops,
// and says nothing about replies when none is (QA #2102: the owner's delete
// stops the chat's running turn since #2324). Read in each language, since
// the bulk line's count picks the singular or the plural sentence.

const locale = vi.hoisted(() => ({ current: "en" as "en" | "es" | "pt" }));
vi.mock("@/app/lib/i18n", async (original) => {
  const i18n = await original<typeof import("@/app/lib/i18n")>();
  return {
    ...i18n,
    t: (source: string, values?: readonly unknown[]) => i18n.translate(locale.current, source, values),
    tCount: (n: number, one: string, other: string, values: readonly unknown[] = [n]) =>
      i18n.translate(locale.current, i18n.countForm(n, one, other), values),
  };
});

afterEach(() => {
  locale.current = "en";
});

describe("deleteStopsReplyText", () => {
  it("says the reply stops for a chat that is still replying", () => {
    expect(deleteStopsReplyText(true)).toBe("This chat is still replying; deleting it stops the reply.");
  });

  it("says nothing for a chat that is not", () => {
    expect(deleteStopsReplyText(false)).toBe("");
  });
});

describe("bulkDeleteStopsRepliesText", () => {
  it("counts the chats still replying", () => {
    expect(bulkDeleteStopsRepliesText(3, 0)).toBe("");
    expect(bulkDeleteStopsRepliesText(3, 1)).toBe("One of these chats is still replying; deleting it stops that reply.");
    expect(bulkDeleteStopsRepliesText(3, 2)).toBe("2 of these chats are still replying; deleting them stops those replies.");
    expect(bulkDeleteStopsRepliesText(2, 2)).toBe("2 of these chats are still replying; deleting them stops those replies.");
  });

  it("reads as the single delete for a delete of one", () => {
    expect(bulkDeleteStopsRepliesText(1, 1)).toBe("This chat is still replying; deleting it stops the reply.");
    expect(bulkDeleteStopsRepliesText(1, 0)).toBe("");
  });

  it("agrees in number in Spanish and Portuguese", () => {
    locale.current = "es";
    expect(deleteStopsReplyText(true)).toBe("Este chat aún está respondiendo; al eliminarlo, se detiene la respuesta.");
    expect(bulkDeleteStopsRepliesText(4, 1)).toBe("Uno de estos chats aún está respondiendo; al eliminarlo, se detiene esa respuesta.");
    expect(bulkDeleteStopsRepliesText(4, 3)).toBe("3 de estos chats aún están respondiendo; al eliminarlos, se detienen esas respuestas.");
    locale.current = "pt";
    expect(deleteStopsReplyText(true)).toBe("Este chat ainda está a responder; eliminá-lo interrompe a resposta.");
    expect(bulkDeleteStopsRepliesText(4, 1)).toBe("Um destes chats ainda está a responder; eliminá-lo interrompe essa resposta.");
    expect(bulkDeleteStopsRepliesText(4, 3)).toBe("3 destes chats ainda estão a responder; eliminá-los interrompe essas respostas.");
  });
});
