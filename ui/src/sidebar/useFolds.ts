import { useCallback, useState } from "react";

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

// useFolds is which sidebar sections and project heads are folded, kept per
// browser. Keys: section:<SectionId>, project:<projectId>, project:other,
// settled, idle. byDefault is a key's state until the owner toggles it.
export function useFolds(): {
  isFolded: (key: string, byDefault?: boolean) => boolean;
  toggle: (key: string, byDefault?: boolean) => void;
} {
  const [folds, setFolds] = useState<Folds>(readFolds);
  const isFolded = useCallback(
    (key: string, byDefault = false) => folds[key] ?? byDefault,
    [folds],
  );
  const toggle = useCallback((key: string, byDefault = false) => {
    setFolds((prev) => {
      const next = { ...prev, [key]: !(prev[key] ?? byDefault) };
      writeStored(STORAGE_KEYS.folds, JSON.stringify(next));
      return next;
    });
  }, []);
  return { isFolded, toggle };
}
