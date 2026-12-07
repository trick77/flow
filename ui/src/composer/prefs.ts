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
  // The effort for models that go by their provider's list, default (the
  // agent's own) included.
  effort?: Effort;
  // The effort last started with on each model that names its own efforts,
  // by modelEffortKey.
  modelEfforts?: Record<string, Effort>;
}

export const PREFS_KEY = STORAGE_KEYS.newSession;

// modelEffortKey is a model's key in StartPrefs.modelEfforts.
export function modelEffortKey(provider: Provider, model: string): string {
  return `${provider}:${model}`;
}

// readModelEfforts keeps the string values of a stored object; anything else
// is undefined.
function readModelEfforts(x: unknown): Record<string, Effort> | undefined {
  if (!x || typeof x !== "object" || Array.isArray(x)) return undefined;
  return Object.fromEntries(
    Object.entries(x).filter(
      (e): e is [string, Effort] => typeof e[1] === "string",
    ),
  );
}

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
    modelEfforts: readModelEfforts(o.modelEfforts),
  };
}

export function savePrefs(prefs: StartPrefs, storage?: Storage): void {
  writeStored(PREFS_KEY, JSON.stringify(prefs), storage);
}
