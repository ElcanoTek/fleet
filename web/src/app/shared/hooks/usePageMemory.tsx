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
// defaults again. Only choices belong here; errors, loading/saving flags and
// fetched data stay in plain useState, so they never come back with a panel.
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
// so an object default would read as a new value each render.

import {
  createContext,
  useCallback,
  useContext,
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

  write(key: string, value: Remembered): void {
    this.values.set(key, value);
    for (const listener of this.listeners) listener();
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
      store.write(key, typeof next === "function" ? next(store.read(key, initial)) : next);
    },
    [store, key, initial],
  );
  return [value, set];
}
