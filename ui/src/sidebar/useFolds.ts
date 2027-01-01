import { useCallback, useMemo, useState } from "react";

import { readStored, STORAGE_KEYS, writeStored } from "../shell/storage";

type Folds = Record<string, boolean>;

// readFolds takes what the browser kept: a JSON object of key → folded.
// Anything else reads as nothing folded by hand.
function readFolds(): Folds {
  try {
    const v: unknown = JSON.parse(readStored(STORAGE_KEYS.folds) ?? "{}");
    if (typeof v !== "object" || v === null || Array.isArray(v)) return {};
    return Object.fromEntries(
      Object.entries(v).filter(
        (e): e is [string, boolean] => typeof e[1] === "boolean",
      ),
    );
  } catch {
    return {};
  }
}

const without = (folds: Folds, keys: string[]): Folds =>
  Object.fromEntries(Object.entries(folds).filter(([k]) => !keys.includes(k)));

// storeFolds applies one change to what is stored now, not to this tab's
// state: another tab may have stored folds of its own since.
function storeFolds(change: (stored: Folds) => Folds) {
  writeStored(STORAGE_KEYS.folds, JSON.stringify(change(readFolds())));
}

// useFolds is which sidebar sections, project heads and groups of started
// sessions are folded, kept per browser. Keys: section:<SectionId>,
// project:<projectId>, project:other, working (by status), settled,
// children:<sessionId>.
// byDefault is a key's state until the owner toggles it; unfold opens a key
// whatever it was; forget puts keys back to their default; keys are those
// with a state of their own.
export function useFolds(): {
  isFolded: (key: string, byDefault?: boolean) => boolean;
  toggle: (key: string, byDefault?: boolean) => void;
  unfold: (key: string) => void;
  forget: (keys: string[]) => void;
  keys: string[];
} {
  const [folds, setFolds] = useState<Folds>(readFolds);
  const isFolded = useCallback(
    (key: string, byDefault = false) => folds[key] ?? byDefault,
    [folds],
  );
  const toggle = useCallback((key: string, byDefault = false) => {
    setFolds((prev) => {
      const set = { [key]: !(prev[key] ?? byDefault) };
      storeFolds((stored) => ({ ...stored, ...set }));
      return { ...prev, ...set };
    });
  }, []);
  const unfold = useCallback((key: string) => {
    setFolds((prev) => {
      if (prev[key] === false) return prev;
      storeFolds((stored) => ({ ...stored, [key]: false }));
      return { ...prev, [key]: false };
    });
  }, []);
  const forget = useCallback((keys: string[]) => {
    setFolds((prev) => {
      if (!keys.some((k) => k in prev)) return prev;
      storeFolds((stored) => without(stored, keys));
      return without(prev, keys);
    });
  }, []);
  const keys = useMemo(() => Object.keys(folds), [folds]);
  return { isFolded, toggle, unfold, forget, keys };
}
