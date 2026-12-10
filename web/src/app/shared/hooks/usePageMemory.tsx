// usePageMemory — a choice a page keeps for as long as it stays open (#2105
// QA). The Analytics tabs render only the open tab's panel, so switching tabs
// unmounts the panel and its useState goes with it: a range, grouping, sort
// or half-typed budget picked on one tab was back to the default after a look
// at another tab.
//
// A panel keeps such a choice in usePageMemory(key, initial) instead of
// useState. The values live in a store that PageMemoryProvider creates and
// owns, in memory only: nothing is written to browser storage or the URL. A
// reload, or leaving the page (which unmounts the provider), starts from the
// defaults again. Choices and unsaved input belong here; errors, loading
// flags and fetched data stay in plain useState, so they never come back with
// a panel. One flag does belong here: that a form's request is still on its
// way (saving, sending, deleting). The request clears it in the store when it
// settles, even after its panel unmounted, so a panel that opens again while
// it is out shows the form busy instead of offering to send the same input a
// second time.
//
// The store is the source of truth while a provider is present: the setter
// writes it directly and every mounted reader of the key follows, so a write
// that lands after its panel unmounted (a budget save clearing the form once
// the request returns) is what the panel shows when it opens again. Such a
// late write must not overwrite what was typed since, so the setter also
// takes an updater, which is given the store's current value (not the value
// the closed panel last rendered): clear a field only if it still holds what
// was sent. Outside a provider the hook is plain component state, so a panel
// rendered on its own (in a test, or a page that does not opt in) behaves as
// before.
//
// Values are primitives: the default is compared by identity on every read,
// so an object default would read as a new value each render. A draft made of
// fields that must change together (a text and the version it was written
// against, an editor's open state and its contents) is kept as one value with
// usePageMemoryObject, which stores it as JSON.
//
// A panel that reads a list and writes to it reads again after a write with
// useReadAfterWrite: a write that settles after its panel closed then reaches
// the panel showing the list by that time, whose own read can predate it.

import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useReducer,
  useRef,
  useState,
  useSyncExternalStore,
  type ReactNode,
} from "react";

type Remembered = string | number | boolean;

class PageMemoryStore {
  private readonly values = new Map<string, Remembered>();
  private readonly listeners = new Set<() => void>();

  read<T extends Remembered>(key: string, initial: T): T {
    return this.values.has(key) ? (this.values.get(key) as T) : initial;
  }

  /** Stores `value` under `key`; false when it was already the value kept
   *  there, which changes nothing and tells no one. */
  write(key: string, value: Remembered): boolean {
    if (this.values.has(key) && this.values.get(key) === value) return false;
    this.values.set(key, value);
    for (const listener of this.listeners) listener();
    return true;
  }

  subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  };
}

const PageMemoryContext = createContext<PageMemoryStore | null>(null);

/** Gives the page under it one in-memory store of remembered choices. */
export function PageMemoryProvider({ children }: { children: ReactNode }) {
  const [store] = useState(() => new PageMemoryStore());
  return <PageMemoryContext.Provider value={store}>{children}</PageMemoryContext.Provider>;
}

const noSubscribe = () => () => {};

/** A new value, or an updater given the current one (as with useState). */
export type PageMemoryUpdate<T> = T | ((current: T) => T);

/**
 * Like useState, but under a PageMemoryProvider the value outlives the
 * component: a remount reads back the last value set for `key`. An updater
 * passed to the setter is given the store's current value, even when the
 * setter belongs to a component that has since unmounted. Keys are per
 * page; prefix them with the panel so two panels never share one.
 */
export function usePageMemory<T extends Remembered>(
  key: string,
  initial: T,
): [T, (next: PageMemoryUpdate<T>) => void] {
  const store = useContext(PageMemoryContext);
  const [local, setLocal] = useState<T>(initial);
  const [, rerender] = useReducer((n: number) => n + 1, 0);
  const value = useSyncExternalStore(
    store ? store.subscribe : noSubscribe,
    () => (store ? store.read(key, initial) : local),
  );
  const set = useCallback(
    (next: PageMemoryUpdate<T>) => {
      if (!store) {
        setLocal(next);
        return;
      }
      // T is a primitive, so a function here is always an updater.
      const changed = store.write(key, typeof next === "function" ? next(store.read(key, initial)) : next);
      // The component that wrote follows its own write even before its
      // subscription is in place (React subscribes after the first paint):
      // otherwise a controlled field typed into straight after it mounts
      // springs back until the subscription catches up.
      if (changed) rerender();
    },
    [store, key, initial],
  );
  return [value, set];
}

/**
 * usePageMemory for a draft of several fields that change together, kept as
 * one JSON value under `key` so a write never leaves half of it behind. null
 * means nothing is kept: a new page starts there, and setting null clears it.
 * An updater is given the kept value, as with usePageMemory.
 */
export function usePageMemoryObject<T extends object>(
  key: string,
): [T | null, (next: PageMemoryUpdate<T | null>) => void] {
  const [raw, setRaw] = usePageMemory<string>(key, "");
  const value = useMemo(() => (raw ? (JSON.parse(raw) as T) : null), [raw]);
  const set = useCallback(
    (next: PageMemoryUpdate<T | null>) =>
      setRaw((current) => {
        const resolved =
          typeof next === "function" ? next(current ? (JSON.parse(current) as T) : null) : next;
        return resolved === null ? "" : JSON.stringify(resolved);
      }),
    [setRaw],
  );
  return [value, set];
}

/**
 * The read again after a write, for a panel that reads a list and writes to
 * it under a PageMemoryProvider. Call the returned function where the panel
 * would call `read` after a write. While the panel that sent the write is
 * open, it reads again itself, as before. If it closed while the write was
 * out, the write is counted under `key` instead, and the panel showing the
 * list by then reads again: it opened while the write was out, so its own
 * read can predate the write (a budget saved, the form cleared, and the
 * budget not listed). Outside a provider it only reads, as before. When
 * `key` changes (another project's list), the panel must read the new list
 * itself, as a fetch keyed on it does: the writes counted under the new key
 * so far are taken as in that read.
 */
export function useReadAfterWrite(key: string, read: () => unknown): () => Promise<void> {
  const [writes, setWrites] = usePageMemory<number>(`${key}.writes`, 0);
  const mounted = useRef(false);
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);
  // The writes counted before this panel opened are in its first read, and
  // those counted under another key before the panel turned to it in the
  // read it makes of that list.
  const seen = useRef({ key, writes });
  useEffect(() => {
    if (seen.current.key !== key) {
      seen.current = { key, writes };
      return;
    }
    if (writes === seen.current.writes) return;
    seen.current = { key, writes };
    // Deferred, so the read's own state updates never run in the effect's
    // synchronous phase (as useCancellableFetch does).
    queueMicrotask(() => {
      if (mounted.current) void read();
    });
  }, [key, writes, read]);
  return useCallback(async () => {
    if (mounted.current) await read();
    else setWrites((n) => n + 1);
  }, [read, setWrites]);
}
