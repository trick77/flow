import { useEffect, useSyncExternalStore } from "react";

import { errorCode, listAgents } from "../api";
import type {
  AgentCatalog,
  ClaudeAuth,
  Composition,
  ErrorCode,
  ModelInfo,
  PermissionMode,
  Project,
  Provider,
  ProviderCapabilities,
  ProviderInfo,
} from "../api/types.gen";
import {
  PERMISSION_MODE_VALUES,
  type TurnOrigin,
} from "../contract/events.gen";
import type { StartPrefs } from "./prefs";

type CatalogState =
  | { state: "loading" }
  | { state: "failed"; error: ErrorCode }
  | { state: "ready"; catalog: AgentCatalog };

// One catalog for the whole app: every composer and New session read the
// same state, so a load that succeeds anywhere names the models everywhere.
let cached: Promise<AgentCatalog> | null = null;
let current: CatalogState = { state: "loading" };
// The last catalog that loaded: a later failed refresh keeps it naming the
// models in the composers.
let known: AgentCatalog | undefined;
const listeners = new Set<() => void>();

function publish(next: CatalogState) {
  current = next;
  if (next.state === "ready") known = next.catalog;
  listeners.forEach((fn) => fn());
}

// loadCatalog asks GET /api/agents once and keeps the answer; fresh asks
// again (a credential may have been added since). A failure is not kept. A
// fresh ask over a loaded catalog keeps showing it until the answer is in.
export function loadCatalog(fresh = false): Promise<AgentCatalog> {
  if (!cached || fresh) {
    const p = listAgents();
    cached = p;
    if (current.state !== "ready") publish({ state: "loading" });
    p.then(
      (catalog) => {
        if (cached === p) publish({ state: "ready", catalog });
      },
      (err: unknown) => {
        if (cached !== p) return;
        cached = null;
        publish({ state: "failed", error: errorCode(err) });
      },
    );
  }
  return cached;
}

// resetCatalog drops the kept answer (tests).
export function resetCatalog(): void {
  cached = null;
  known = undefined;
  current = { state: "loading" };
  listeners.forEach((fn) => fn());
}

function subscribe(fn: () => void): () => void {
  listeners.add(fn);
  return () => {
    listeners.delete(fn);
  };
}

// useCatalog is the shared catalog state, loaded on first use (asked again
// on mount when fresh); retry asks again.
export function useCatalog(fresh = false): [CatalogState, () => void] {
  const state = useSyncExternalStore(subscribe, () => current);
  useEffect(() => {
    // A rejection is in the state already.
    loadCatalog(fresh).catch(() => {});
  }, [fresh]);
  const retry = () => {
    loadCatalog(true).catch(() => {});
  };
  return [state, retry];
}

// useKnownCatalog is the last catalog that loaded, for naming models; it
// asks for one when there is none yet.
export function useKnownCatalog(): AgentCatalog | undefined {
  useSyncExternalStore(subscribe, () => current);
  useEffect(() => {
    loadCatalog().catch(() => {});
  }, []);
  return known;
}

// useLoadedCatalog is the last catalog that loaded, without asking for one:
// for a view inside the app shell, which loads it (useKnownCatalog).
export function useLoadedCatalog(): AgentCatalog | undefined {
  useSyncExternalStore(subscribe, () => current);
  return known;
}

// refreshCatalog asks again in the background (New session on show: a
// credential may have been added in Settings meanwhile).
export function refreshCatalog(): void {
  loadCatalog(true).catch(() => {});
}

// Claude's model families: the catalog lists their aliases (opus), the
// newest release of each; a turn reports the release that ran
// (claude-opus-5-5).
const CLAUDE_FAMILIES = ["fable", "opus", "sonnet", "haiku"] as const;

// claudeFamily is the family of an alias or a release id; undefined for any
// other model.
export function claudeFamily(id: string): string | undefined {
  return CLAUDE_FAMILIES.find((f) => id === f || id.startsWith(`claude-${f}-`));
}

// releaseLabel names a Claude release id ("claude-opus-5-5" → "Opus 5.5"; a
// date suffix is left out); undefined for an alias or any other model.
export function releaseLabel(id: string): string | undefined {
  const family = claudeFamily(id);
  if (family === undefined || id === family) return undefined;
  const version = id
    .slice(`claude-${family}-`.length)
    .split("-")
    .filter((p) => /^\d{1,4}$/.test(p))
    .join(".");
  const name = family[0].toUpperCase() + family.slice(1);
  return version ? `${name} ${version}` : name;
}

// modelLabel is a model's name from the catalog, else a release's name, else
// its id.
export function modelLabel(
  catalog: AgentCatalog | undefined,
  provider: Provider,
  model: string,
): string {
  const p = catalog?.providers.find((x) => x.provider === provider);
  return (
    p?.models.find((m) => m.id === model)?.label ?? releaseLabel(model) ?? model
  );
}

// ranLabel names a session's model by the release it last ran on: an alias
// (opus) with a release of its family among ran is that release's name
// ("Opus 5.5"), anything else modelLabel.
export function ranLabel(
  catalog: AgentCatalog | undefined,
  provider: Provider,
  model: string,
  ran: readonly string[] | undefined,
): string {
  const family = claudeFamily(model);
  if (family === model) {
    const release = ran?.find(
      (r) => claudeFamily(r) === family && r !== family,
    );
    const label = release && releaseLabel(release);
    if (label) return label;
  }
  return modelLabel(catalog, provider, model);
}

// capabilitiesOf is what a provider declares it can do; undefined while the
// catalog is not loaded or does not list it.
export function capabilitiesOf(
  catalog: AgentCatalog | undefined,
  provider: Provider | undefined,
): ProviderCapabilities | undefined {
  if (provider === undefined) return undefined;
  return catalog?.providers.find((p) => p.provider === provider)?.capabilities;
}

// taskStoppable: the stop of one background task by its id is offered now.
// An agent without taskStopInTurn acts on it only with no turn open, or in a
// turn covering a background subagent while its own run is not going, and
// drops it silently otherwise. "No turn open, or the open turn is the
// agent's own" approximates that: a stop offered in an agent-begun turn can
// still be dropped, so a taken stop is released after STOP_PENDING_MS.
// Unknown capabilities (a catalog that did not load) offer the stop only
// where every agent acts on it: no dead button on an agent that drops
// in-turn stops; one that takes them loses the stop during the owner's turn
// until the catalog is there.
export function taskStoppable(
  caps: ProviderCapabilities | undefined,
  turnOpen: boolean,
  turnOrigin: TurnOrigin | undefined,
): boolean {
  if (caps !== undefined) {
    if (!caps.taskStop) return false;
    if (caps.taskStopInTurn) return true;
  }
  return !turnOpen || turnOrigin === "provider";
}

// STOP_PENDING_MS: a stop the server took that has not ended its task by
// then can be tried again (the agent may have dropped it). It applies to
// every agent: one that never drops a stop may show the button again while
// the stop still winds down; a second stop is harmless.
export const STOP_PENDING_MS = 10_000;

// anyModelLabel names a bare model id (no provider): the label of the first
// provider that lists it, available or not, else the id.
export function anyModelLabel(
  catalog: AgentCatalog | undefined,
  model: string,
): string {
  for (const p of catalog?.providers ?? []) {
    const m = p.models.find((x) => x.id === model);
    if (m) return m.label;
  }
  return releaseLabel(model) ?? model;
}

// compositionOf is the composition with that id, available or not.
export function compositionOf(
  catalog: AgentCatalog | undefined,
  id: string,
): Composition | undefined {
  for (const p of catalog?.providers ?? []) {
    const c = p.compositions?.find((x) => x.id === id);
    if (c) return c;
  }
  return undefined;
}

// compositionModels are the labels of a composition's models, the
// orchestrator's first, each once.
export function compositionModels(
  catalog: AgentCatalog | undefined,
  c: Composition,
): string[] {
  const labels = [c.orchestrator, ...c.subagents].map((r) =>
    r.provider
      ? modelLabel(catalog, r.provider, r.model)
      : anyModelLabel(catalog, r.model),
  );
  return [...new Set(labels)];
}

// Choice is a model of a provider, or one of its compositions: then model
// carries the composition's id (the form names it, not this label).
export interface Choice {
  provider: ProviderInfo;
  model: ModelInfo;
  composition?: Composition;
}

// StoredDefaults are the default models kept on the server: a bare model
// id (no provider), a composition's id, or empty for none.
interface StoredDefaults {
  project?: string;
  owner?: string;
}

// choiceKey identifies a model across providers: two agents may offer the
// same model id. Provider names hold no colon, so the first one splits.
export function choiceKey(provider: Provider, model: string): string {
  return `${provider}:${model}`;
}

export function parseChoiceKey(
  key: string,
): { provider: Provider; model: string } | undefined {
  const i = key.indexOf(":");
  if (i <= 0) return undefined;
  return { provider: key.slice(0, i) as Provider, model: key.slice(i + 1) };
}

// findModel is the model offered by an available provider: that provider's
// when one is given, else the first that offers it. A provider's available
// compositions match by id after its models.
export function findModel(
  catalog: AgentCatalog,
  model: string | undefined,
  provider?: Provider,
): Choice | undefined {
  for (const p of catalog.providers) {
    if (!p.available) continue;
    if (provider !== undefined && p.provider !== provider) continue;
    const m = p.models.find((x) => x.id === model);
    if (m) return { provider: p, model: m };
    const c = p.compositions?.find((x) => x.available && x.id === model);
    if (c) {
      return {
        provider: p,
        model: { id: c.id, label: c.id },
        composition: c,
      };
    }
  }
  return undefined;
}

// defaultChoice is the model a start begins with, the first an available
// provider offers of: the project's stored default, the owner's, the
// remembered one, else the first available provider's default (or its first
// model). A stored id two agents offer goes to the remembered agent first. A
// stored composition that is not available is skipped. Undefined when no
// provider is available. eligible narrows every step: one it refuses is
// skipped, and the last step takes a provider's first eligible model when
// its default is not.
export function defaultChoice(
  catalog: AgentCatalog,
  prefs: StartPrefs,
  stored: StoredDefaults = {},
  eligible: (c: Choice) => boolean = () => true,
): Choice | undefined {
  const ok = (c: Choice | undefined) => (c && eligible(c) ? c : undefined);
  const storedChoice = (id: string | undefined) => {
    if (!id) return undefined;
    return (
      ok(
        prefs.provider !== undefined
          ? findModel(catalog, id, prefs.provider)
          : undefined,
      ) ?? ok(findModel(catalog, id))
    );
  };
  const fromStore = storedChoice(stored.project) ?? storedChoice(stored.owner);
  if (fromStore) return fromStore;
  const remembered = ok(findModel(catalog, prefs.model, prefs.provider));
  if (remembered) return remembered;
  for (const provider of catalog.providers) {
    if (!provider.available) continue;
    const models = [
      ...provider.models.filter((m) => m.id === provider.defaultModel),
      ...provider.models,
    ];
    const model = models.find((m) => eligible({ provider, model: m }));
    if (model) return { provider, model };
  }
  return undefined;
}

// specCapable: a spec session may run on this choice now. A composition never
// writes a spec; a model does when the catalog says its reviewer can run.
export function specCapable(c: Choice): boolean {
  return !c.composition && c.provider.available && c.model.spec === true;
}

// defaultMode is the mode every new session starts in: plan, else the most
// careful the catalog offers (its list runs from least to most permissive).
// Never remembered: a session started in a looser mode must not make the
// next one start there.
export function defaultMode(catalog: AgentCatalog): PermissionMode | undefined {
  if (catalog.modes.includes("plan")) return "plan";
  return catalog.modes[0];
}

// toggledMode is the mode Shift+Tab in a composer switches to: plan and
// auto back and forth, any other mode to plan. None when that one is not
// offered or lies above the cap.
export function toggledMode(
  mode: PermissionMode,
  modes: readonly PermissionMode[],
  cap?: PermissionMode,
): PermissionMode | undefined {
  const next: PermissionMode = mode === "plan" ? "auto" : "plan";
  return modes.includes(next) && !aboveCap(next, cap) ? next : undefined;
}

// defaultAuth is the Claude credential a start uses: the stored setup-token
// when there is one (the server's own default), else the first usable.
export function defaultAuth(provider: ProviderInfo): ClaudeAuth | undefined {
  const auths = provider.claudeAuths ?? [];
  if (auths.includes("subscription_token")) return "subscription_token";
  return auths[0];
}

// defaultProject is the project of the session on screen (current), else the
// remembered one while it exists, else the first.
export function defaultProject(
  projects: readonly Project[],
  prefs: StartPrefs,
  current?: string,
): Project | undefined {
  return (
    projects.find((p) => p.id === current) ??
    projects.find((p) => p.id === prefs.projectId) ??
    projects[0]
  );
}

// aboveCap: mode is more permissive than cap in the contract's order (least
// to most permissive), so a cap the catalog does not list still holds.
// Without a cap, or an unknown one, nothing is.
export function aboveCap(
  mode: PermissionMode,
  cap: PermissionMode | undefined,
): boolean {
  if (!cap) return false;
  const capAt = PERMISSION_MODE_VALUES.indexOf(cap);
  return capAt >= 0 && PERMISSION_MODE_VALUES.indexOf(mode) > capAt;
}
