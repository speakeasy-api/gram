import { useState, useEffect, useCallback, useRef } from "react";

// The browser sends a storage event only to other documents, so instances of
// this hook in the same tab hear about each other's writes through this event.
const SAME_DOCUMENT_EVENT = "local-storage-state";

type SameDocumentChange = { key: string; value: unknown };

export function useLocalStorageState<T>(
  key: string,
  defaultValue: T,
): readonly [T, (val: T | ((prev: T) => T)) => void] {
  const readValue = useCallback((): T => {
    try {
      const item = window.localStorage.getItem(key);
      return item !== null ? (JSON.parse(item) as T) : defaultValue;
    } catch (err) {
      console.warn(`useLocalStorageState: Error reading key "${key}"`, err);
      return defaultValue;
    }
  }, [key, defaultValue]);

  const [value, setValue] = useState<T>(readValue);
  // A functional update builds on the stored value, which already holds writes
  // from other tabs and other instances. When the browser refuses to store a
  // value, the in-memory one is the latest instead.
  const latest = useRef(value);
  const storageFailed = useRef(false);

  const setStoredValue = useCallback(
    (val: T | ((prev: T) => T)) => {
      const previous = storageFailed.current ? latest.current : readValue();
      const newValue =
        typeof val === "function" ? (val as (p: T) => T)(previous) : val;
      latest.current = newValue;
      try {
        window.localStorage.setItem(key, JSON.stringify(newValue));
        storageFailed.current = false;
      } catch (err) {
        storageFailed.current = true;
        console.warn(`useLocalStorageState: Error setting key "${key}"`, err);
      }
      setValue(newValue);
      window.dispatchEvent(
        new CustomEvent<SameDocumentChange>(SAME_DOCUMENT_EVENT, {
          detail: { key, value: newValue },
        }),
      );
    },
    [key, readValue],
  );

  // Sync changes from other tabs and from other instances in this tab.
  useEffect(() => {
    const onStorage = (event: StorageEvent) => {
      if (event.key === key) {
        const next = event.newValue
          ? (JSON.parse(event.newValue) as T)
          : defaultValue;
        latest.current = next;
        setValue(next);
      }
    };
    const onSameDocument = (event: Event) => {
      const change = (event as CustomEvent<SameDocumentChange>).detail;
      if (change.key === key) {
        latest.current = change.value as T;
        setValue(change.value as T);
      }
    };
    window.addEventListener("storage", onStorage);
    window.addEventListener(SAME_DOCUMENT_EVENT, onSameDocument);
    return () => {
      window.removeEventListener("storage", onStorage);
      window.removeEventListener(SAME_DOCUMENT_EVENT, onSameDocument);
    };
  }, [key, defaultValue]);

  return [value, setStoredValue] as const;
}
