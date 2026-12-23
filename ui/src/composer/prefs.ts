import { readStored, STORAGE_KEYS, writeStored } from "../shell/storage";

// What a new session starts with, as this browser last used it. Only a
// convenience: storage may be missing, full, blocked or hold anything, and
// every value is checked against the live lists before it is used. The model,
// the mode and the effort are not among them: every session starts on the
// default model (defaultChoice), in plan mode, on that model's default effort
// (values stored by an earlier version are ignored).
export interface StartPrefs {
  projectId?: string;
}

export const PREFS_KEY = STORAGE_KEYS.newSession;

export function loadPrefs(storage?: Storage): StartPrefs {
  const raw = readStored(PREFS_KEY, storage);
  let v: unknown;
  try {
    v = raw ? JSON.parse(raw) : null;
  } catch {
    return {};
  }
  if (!v || typeof v !== "object") return {};
  const o = v as Record<string, unknown>;
  return {
    projectId: typeof o.projectId === "string" ? o.projectId : undefined,
  };
}

export function savePrefs(prefs: StartPrefs, storage?: Storage): void {
  writeStored(PREFS_KEY, JSON.stringify(prefs), storage);
}
