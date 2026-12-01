import type { Effort, Provider } from "../api/types.gen";
import { readStored, STORAGE_KEYS, writeStored } from "../shell/storage";

// What a new session starts with, as this browser last used it. Only a
// convenience: storage may be missing, full, blocked or hold anything, and
// every value is checked against the live lists before it is used. The mode
// is not among them: every session starts in plan mode (a mode stored by an
// earlier version is ignored).
export interface StartPrefs {
  projectId?: string;
  // The model's provider: two agents may offer the same model id. Prefs
  // stored before it was kept have none; the model then goes by id alone.
  provider?: Provider;
  model?: string;
  // The effort, default (the agent's own) included; checked against the
  // model's provider's list.
  effort?: Effort;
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
  const str = (x: unknown) => (typeof x === "string" ? x : undefined);
  return {
    projectId: str(o.projectId),
    provider: str(o.provider) as Provider | undefined,
    model: str(o.model),
    effort: str(o.effort) as Effort | undefined,
  };
}

export function savePrefs(prefs: StartPrefs, storage?: Storage): void {
  writeStored(PREFS_KEY, JSON.stringify(prefs), storage);
}
