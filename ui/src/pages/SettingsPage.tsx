import {
  useCallback,
  useEffect,
  useRef,
  useState,
  type FormEvent,
} from "react";
import { useTranslation } from "react-i18next";

import {
  ApiError,
  createApiKey,
  deleteApiKey,
  errorCode,
  getConnections,
  getProfile,
  syncConfigRepo,
  updateProfile,
} from "../api";
import {
  AGENT_LANGUAGE_VALUES,
  type AgentLanguage,
  type ApiKey,
  type ConfigSync,
  type ErrorCode,
  type GitHubConnection,
  type Profile,
  type Sandbox,
} from "../api/types.gen";
import { refreshCatalog } from "../composer";
import { formatDateTime, formatNumber } from "../i18n/format";
import "../i18n/lazy/mcp";
import "../i18n/lazy/notifications";
import "../i18n/lazy/projects";
import "../i18n/lazy/settings";
import { NotificationsSection } from "../notifications/NotificationsSection";
import { clear, notify, showFailure } from "../notify";
import { Icon, type IconName } from "../shell";
import type { SettingsTab } from "../shell/route";
import { SignalsSection } from "../signals";
import { Tabs, tabId, panelId } from "../usage/Tabs";
import { ApiTokens } from "./ApiTokens";
import { DeployServers } from "./DeployServers";
import {
  CompositionList,
  DefaultModelSelect,
  useDefaultModelLabel,
} from "./DefaultModelField";
import { GitHubRow } from "./GitHubRow";
import { Harnesses } from "./Harnesses";
import { McpServers } from "./McpServers";
import { Page } from "./Page";
import { NetworkSection } from "../egress/NetworkSection";
import { SandboxSection } from "./SandboxSection";
import { SettingLine, SettingRow } from "./SettingRow";

// MAX_SECRET is the backend's bound on a stored secret (credentials.MaxSecret).
const MAX_SECRET = 4096;

type Loaded =
  | { kind: "loading" }
  | { kind: "failed"; code: ErrorCode }
  | {
      kind: "ready";
      profile: Profile;
      keys: ApiKey[];
      github: GitHubConnection;
    };

// SettingsPage is the owner's profile (the git identity sessions commit with)
// and the connections: GitHub and the agent credentials (the Claude
// subscription token and API key, and the DeepSeek key OpenCode uses, shown
// only as stored or not, never as their values), the one sandbox and its
// harnesses, and the read-only API tokens. They sit in four tabs, one
// address each; the tab is given (controlled), else the page holds it.
// alerts are the reasons Settings needs a look (as the dot on its entry in
// the sidebar): non-empty, the Sandbox tab carries that dot.
// connectionsRev counts the app stream's connections.updated frames: each
// one reads the connections again. profileRev counts its profile.updated
// frames: each one reads the profile again for the config sync state (the
// forms keep what is being edited).
export function SettingsPage({
  sandbox,
  onBack,
  tab,
  onTab,
  alerts,
  connectionsRev = 0,
  profileRev = 0,
  egressWaiting = 0,
  egressUnseen = 0,
  onOpenNetwork,
}: {
  // sandbox: the one sandbox, as the app stream keeps it.
  sandbox?: Sandbox;
  onBack?: () => void;
  tab?: SettingsTab;
  onTab?: (tab: SettingsTab) => void;
  alerts?: readonly string[];
  connectionsRev?: number;
  profileRev?: number;
  // egressWaiting: the open network questions; a change reads the Network
  // section again. egressUnseen: the unapproved hosts not seen yet.
  // onOpenNetwork opens the host lists.
  egressWaiting?: number;
  egressUnseen?: number;
  onOpenNetwork?: () => void;
}) {
  const { t } = useTranslation("settings");
  const [innerTab, setInnerTab] = useState<SettingsTab>("general");
  const active = tab ?? innerTab;
  const pick = onTab ?? setInnerTab;
  const [loaded, setLoaded] = useState<Loaded>({ kind: "loading" });
  // Bumped to read the connections again after an action of this page.
  const [refetch, setRefetch] = useState(0);

  // Until the page has loaded once, each read (the first, a connections
  // change, an action) loads the whole page: a failed load gets another try,
  // and a change during the first load replaces its answer. Once loaded, a
  // read changes only the connections; a failed one keeps what is shown (the
  // stream or the next action reads again).
  const ready = useRef(false);
  useEffect(() => {
    // A credential stored or removed changes which models can run: the
    // catalog is asked again with the connections.
    refreshCatalog();
    let live = true;
    if (!ready.current) {
      Promise.all([getProfile(), getConnections()]).then(
        ([profile, connections]) => {
          if (!live) return;
          ready.current = true;
          setLoaded({
            kind: "ready",
            profile,
            keys: connections.apiKeys,
            github: connections.github,
          });
        },
        (err: unknown) => {
          if (live) setLoaded({ kind: "failed", code: errorCode(err) });
        },
      );
      return () => {
        live = false;
      };
    }
    getConnections().then(
      (c) => {
        if (live) {
          setLoaded((l) =>
            l.kind === "ready"
              ? { ...l, keys: c.apiKeys, github: c.github }
              : l,
          );
        }
      },
      () => undefined,
    );
    return () => {
      live = false;
    };
  }, [connectionsRev, refetch]);

  // The config sync state, newest answer wins: the profile read on a
  // profile.updated, a Sync now.
  const syncSeq = useRef(0);
  const setSync = useCallback((configSync: ConfigSync, wins = true) => {
    if (wins) syncSeq.current++;
    setLoaded((l) =>
      l.kind === "ready" ? { ...l, profile: { ...l.profile, configSync } } : l,
    );
  }, []);
  // The sandbox auto-update switch's value: the profile read on a
  // profile.updated carries a change made elsewhere into the page.
  const setSandboxAutoUpdate = useCallback((sandboxAutoUpdate: boolean) => {
    setLoaded((l) =>
      l.kind === "ready"
        ? { ...l, profile: { ...l.profile, sandboxAutoUpdate } }
        : l,
    );
  }, []);
  // Bumped to read the profile again after a save changed the repository.
  const [reread, setReread] = useState(0);
  // A save of the agent form answers with the state from before the sync it
  // may have started; the server publishes that sync's states right after,
  // possibly before this answer. Shown, but it drops no read in flight, and
  // a changed repository reads the profile once more: a read that landed
  // before this answer is not left overwritten.
  const onSaved = useCallback(
    (configSync: ConfigSync, repoChanged: boolean) => {
      setSync(configSync, false);
      if (repoChanged) setReread((n) => n + 1);
    },
    [setSync],
  );
  useEffect(() => {
    // The first load reads the profile itself.
    if (!ready.current) return;
    let live = true;
    const asked = syncSeq.current;
    getProfile().then(
      (p) => {
        if (!live) return;
        if (asked === syncSeq.current) setSync(p.configSync);
        setSandboxAutoUpdate(p.sandboxAutoUpdate);
      },
      () => undefined,
    );
    return () => {
      live = false;
    };
  }, [profileRev, reread, setSync, setSandboxAutoUpdate]);

  const setKeys = (update: (keys: ApiKey[]) => ApiKey[]) =>
    setLoaded((l) => (l.kind === "ready" ? { ...l, keys: update(l.keys) } : l));
  const onConnected = useCallback((github: GitHubConnection) => {
    setLoaded((l) => (l.kind === "ready" ? { ...l, github } : l));
    setRefetch((n) => n + 1);
  }, []);
  const onChanged = useCallback(() => setRefetch((n) => n + 1), []);
  // Bumped to read the MCP servers again after Signals chose another one.
  const [signalServerRev, setSignalServerRev] = useState(0);

  // The tab bar; the Sandbox tab carries the dot and the alert reasons.
  const alert = (alerts ?? []).join(", ");
  const tabs: [SettingsTab, string, string?][] = [
    ["general", t("tabGeneral")],
    ["agent", t("tabAgent")],
    ["connections", t("tabConnections")],
    ["sandbox", t("tabSandbox"), alert === "" ? undefined : alert],
  ];

  return (
    <Page title={t("title")} lead={t("lead")} onBack={onBack} sandbox={sandbox}>
      <Tabs
        label={t("tabs")}
        idBase="set"
        tabs={tabs}
        value={active}
        onChange={pick}
      />
      {loaded.kind === "failed" && (
        <p className="page-error" role="alert">
          {t("loadFailed")} {t(loaded.code, { ns: "errors" })}
        </p>
      )}
      {loaded.kind === "ready" && (
        <div
          role="tabpanel"
          id={panelId("set")}
          aria-labelledby={tabId("set", active)}
        >
          <div hidden={active !== "general"}>
            <section className="set-sec" aria-labelledby="set-profile">
              <div>
                <h2 id="set-profile">{t("profile")}</h2>
                <p className="sec-hint">{t("profileHint")}</p>
              </div>
              <ProfileRows initial={loaded.profile} />
            </section>
            <NotificationsSection initial={loaded.profile} />
            <section className="set-sec" aria-labelledby="set-tokens">
              <div>
                <h2 id="set-tokens">{t("tokens")}</h2>
                <p className="sec-hint">{t("tokensHint")}</p>
              </div>
              <ApiTokens />
            </section>
          </div>
          <div hidden={active !== "agent"}>
            <section className="set-sec" aria-labelledby="set-agent">
              <div>
                <h2 id="set-agent">{t("agent")}</h2>
                <p className="sec-hint">{t("agentHint")}</p>
              </div>
              <AgentRows
                initial={loaded.profile}
                sync={loaded.profile.configSync}
                onSync={setSync}
                onSaved={onSaved}
              />
            </section>
            <section className="set-sec" aria-labelledby="set-harnesses">
              <div>
                <h2 id="set-harnesses">{t("harnesses")}</h2>
                <p className="sec-hint">{t("harnessesHint")}</p>
              </div>
              <Harnesses sandbox={sandbox} />
            </section>
          </div>
          <div hidden={active !== "connections"}>
            <section className="set-sec" aria-labelledby="set-connections">
              <div>
                <h2 id="set-connections">{t("connections")}</h2>
                <p className="sec-hint">{t("connectionsHint")}</p>
              </div>
              <div className="conn">
                <GitHubRow
                  connection={loaded.github}
                  onConnected={onConnected}
                  onChanged={onChanged}
                />
                <SecretRow
                  kind="claude_token"
                  icon="agent"
                  texts={{
                    name: "claudeToken",
                    hint: "claudeTokenHint",
                    placeholder: "claudeTokenPlaceholder",
                  }}
                  stored={loaded.keys.find((k) => isSecret(k, "claude_token"))}
                  onChange={setKeys}
                />
                <SecretRow
                  kind="anthropic"
                  icon="key"
                  texts={{
                    name: "anthropicKey",
                    hint: "anthropicKeyHint",
                    placeholder: "anthropicKeyPlaceholder",
                  }}
                  stored={loaded.keys.find((k) => isSecret(k, "anthropic"))}
                  onChange={setKeys}
                />
                <SecretRow
                  kind="opencode_provider"
                  provider="deepseek"
                  icon="key"
                  texts={{
                    name: "deepseekKey",
                    hint: "deepseekKeyHint",
                    placeholder: "deepseekKeyPlaceholder",
                  }}
                  stored={loaded.keys.find((k) =>
                    isSecret(k, "opencode_provider", "deepseek"),
                  )}
                  onChange={setKeys}
                />
                <SecretRow
                  kind="opencode_provider"
                  provider="xiaomi"
                  icon="key"
                  texts={{
                    name: "xiaomiKey",
                    hint: "xiaomiKeyHint",
                    placeholder: "xiaomiKeyPlaceholder",
                  }}
                  stored={loaded.keys.find((k) =>
                    isSecret(k, "opencode_provider", "xiaomi"),
                  )}
                  onChange={setKeys}
                />
              </div>
            </section>
            <section className="set-sec" aria-labelledby="set-mcp">
              <div>
                <h2 id="set-mcp">{t("section", { ns: "mcp" })}</h2>
                <p className="sec-hint">{t("sectionHint", { ns: "mcp" })}</p>
              </div>
              <McpServers reloadKey={signalServerRev} />
            </section>
            <section className="set-sec" aria-labelledby="set-signals">
              <div>
                <h2 id="set-signals">{t("section", { ns: "signals" })}</h2>
                <p className="sec-hint">
                  {t("sectionHint", { ns: "signals" })}
                </p>
              </div>
              <SignalsSection
                onServerChosen={() => setSignalServerRev((n) => n + 1)}
              />
            </section>
            <section className="set-sec" aria-labelledby="set-deploy">
              <div>
                <h2 id="set-deploy">{t("deploy")}</h2>
                <p className="sec-hint">{t("deployHint")}</p>
              </div>
              <DeployServers />
            </section>
          </div>
          <div hidden={active !== "sandbox"}>
            <section className="set-sec" aria-labelledby="set-sandbox">
              <div>
                <h2 id="set-sandbox">{t("sandbox")}</h2>
                <p className="sec-hint">{t("sandboxHint")}</p>
              </div>
              <SandboxSection sandbox={sandbox} profile={loaded.profile} />
            </section>
            <section className="set-sec" aria-labelledby="set-network">
              <div>
                <h2 id="set-network">{t("section", { ns: "egress" })}</h2>
                <p className="sec-hint">{t("sectionHint", { ns: "egress" })}</p>
              </div>
              <NetworkSection
                waiting={egressWaiting}
                unseen={egressUnseen}
                onManage={onOpenNetwork ?? (() => {})}
              />
            </section>
          </div>
        </div>
      )}
    </Page>
  );
}

// Failure is a form's failed request: the field the server named, if any,
// and its error code.
type Failure = { field?: string; code: ErrorCode };

function failureOf(err: unknown): Failure {
  return {
    field: err instanceof ApiError ? err.field : undefined,
    code: errorCode(err),
  };
}

type Identity = Pick<Profile, "gitName" | "gitEmail">;

// ProfileRows is the git identity, a row for each half. The empty half says
// so when only one is set: sessions then get none.
function ProfileRows({ initial }: { initial: Profile }) {
  const { t } = useTranslation("settings");
  const [saved, setSaved] = useState<Identity>({
    gitName: initial.gitName,
    gitEmail: initial.gitEmail,
  });
  const half = (saved.gitName === "") !== (saved.gitEmail === "");
  const stored = (p: Profile) => {
    setSaved({ gitName: p.gitName, gitEmail: p.gitEmail });
    notify({ title: t("saved"), body: "", icon: "check" });
  };
  const row = (
    field: keyof Identity,
    texts: {
      label: "gitName" | "gitEmail";
      placeholder: "gitNamePlaceholder" | "gitEmailPlaceholder";
      invalid: "invalidGitName" | "invalidGitEmail";
    },
    email: boolean,
  ) => {
    const v = saved[field];
    return (
      <SettingRow
        label={t(texts.label)}
        value={v === "" ? (half ? t("identityHalf") : t("notSet")) : v}
        tone={v === "" ? (half ? "warn" : "muted") : undefined}
        hint={t("identityHint")}
        saved={v}
        dirty={(d) => d.trim() !== v}
        save={(d) =>
          updateProfile(
            field === "gitName" ? { gitName: d } : { gitEmail: d },
          ).then(stored)
        }
        slot={`settings-profile-${field}-save`}
        fieldError={(f) => (f.field === field ? t(texts.invalid) : undefined)}
      >
        {({ draft, set, invalid, inputId, hintId }) => (
          <input
            id={inputId}
            className="input"
            type="text"
            inputMode={email ? "email" : undefined}
            autoComplete="off"
            autoFocus
            placeholder={t(texts.placeholder)}
            value={draft}
            aria-describedby={hintId}
            aria-invalid={invalid === field || undefined}
            onChange={(e) => set(e.target.value)}
          />
        )}
      </SettingRow>
    );
  };
  return (
    <div className="conn">
      {row(
        "gitName",
        {
          label: "gitName",
          placeholder: "gitNamePlaceholder",
          invalid: "invalidGitName",
        },
        false,
      )}
      {row(
        "gitEmail",
        {
          label: "gitEmail",
          placeholder: "gitEmailPlaceholder",
          invalid: "invalidGitEmail",
        },
        true,
      )}
    </div>
  );
}

// MAX_INSTRUCTIONS is the backend's bound on the standing instructions, in
// bytes of UTF-8 (profile.MaxInstructions).
const MAX_INSTRUCTIONS = 4000;

const encoder = new TextEncoder();

// INSTRUCTION_EDGE is what is trimmed off both ends of the standing
// instructions, the same set as the backend's instructionEdge
// (backend/internal/profile/api.go): Unicode White_Space and U+FEFF (a byte
// order mark in front). Not String.prototype.trim: it keeps U+0085, which the
// backend trims. Inside the text U+FEFF stays, as on the server.
const INSTRUCTION_EDGE: ReadonlySet<number> = new Set([
  0x09,
  0x0a,
  0x0b,
  0x0c,
  0x0d,
  0x20,
  0x85,
  0xa0,
  0x1680,
  ...Array.from({ length: 11 }, (_, i) => 0x2000 + i),
  0x2028,
  0x2029,
  0x202f,
  0x205f,
  0x3000,
  0xfeff,
]);

// normaliseInstructions is the standing instructions as the backend stores
// them (normaliseInstructions in backend/internal/profile/api.go): line ends
// as \n, INSTRUCTION_EDGE trimmed off both ends.
export function normaliseInstructions(text: string): string {
  const s = text.replace(/\r\n?/g, "\n");
  let start = 0;
  let end = s.length;
  while (start < end && INSTRUCTION_EDGE.has(s.charCodeAt(start))) start++;
  while (end > start && INSTRUCTION_EDGE.has(s.charCodeAt(end - 1))) end--;
  return s.slice(start, end);
}

// instructionBytes counts the standing instructions as the backend does:
// normalised, bytes of UTF-8.
function instructionBytes(text: string): number {
  return encoder.encode(normaliseInstructions(text)).length;
}

type AgentFields = Pick<
  Profile,
  | "defaultModel"
  | "agentLanguage"
  | "agentInstructions"
  | "claudeAttribution"
  | "configRepo"
>;

// agentDefaults is the agent part of a profile, defaults for what it lacks.
function agentDefaults(p: Partial<AgentFields>): Required<AgentFields> {
  return {
    defaultModel: p.defaultModel ?? "",
    agentLanguage: p.agentLanguage ?? "auto",
    agentInstructions: p.agentInstructions ?? "",
    claudeAttribution: p.claudeAttribution ?? false,
    configRepo: p.configRepo ?? "",
  };
}

// syncFailureKeys says why a config sync failed, by its error code.
const syncFailureKeys: Partial<
  Record<
    ErrorCode,
    | "configSyncConflict"
    | "configSyncUpstream"
    | "configSyncNoSandbox"
    | "configSyncOldSandbox"
  >
> = {
  conflict: "configSyncConflict",
  upstream: "configSyncUpstream",
  sandbox_unavailable: "configSyncNoSandbox",
  not_implemented: "configSyncOldSandbox",
};

// ConfigSyncLine is the config repository's sync state in one line.
function ConfigSyncLine({ sync }: { sync: ConfigSync }) {
  const { t } = useTranslation("settings");
  const commit = sync.commit?.slice(0, 7) ?? "";
  if (sync.state === "failed") {
    const why = t(
      (sync.errorCode && syncFailureKeys[sync.errorCode]) ?? "configSyncFailed",
    );
    return (
      <span className="err" role="status">
        {commit === "" ? why : `${why} ${t("configSyncUsing", { commit })}`}
      </span>
    );
  }
  let text: string;
  if (sync.state === "syncing") {
    text = t("configSyncing");
  } else if (sync.state === "synced") {
    const files = sync.files ?? 0;
    const args = { count: files, n: formatNumber(files), commit };
    text = sync.syncedAt
      ? t("configSynced", {
          ...args,
          time: formatDateTime(new Date(sync.syncedAt)),
        })
      : t("configSyncedUndated", args);
  } else {
    text = t("configSyncNever");
  }
  return (
    <span className="form-status" role="status">
      {text}
    </span>
  );
}

// The agent languages offered, labelled as each names itself.
const languageKeys: Record<
  AgentLanguage,
  "langAuto" | "langEn" | "langDe" | "langDeCh"
> = {
  auto: "langAuto",
  en: "langEn",
  de: "langDe",
  "de-CH": "langDeCh",
};

// syncShortKeys is a sync state in a word or two, for the row's value.
const syncShortKeys: Record<
  ConfigSync["state"],
  | "configShortNever"
  | "configShortSyncing"
  | "configShortSynced"
  | "configShortFailed"
> = {
  never: "configShortNever",
  syncing: "configShortSyncing",
  synced: "configShortSynced",
  failed: "configShortFailed",
};

// firstLine is the start of the standing instructions for the row's value:
// their first line, an ellipsis when more follow.
function firstLine(text: string): string {
  const at = text.indexOf("\n");
  return at < 0 ? text : `${text.slice(0, at)} …`;
}

// AgentRows is how the agents of new sessions work with the owner, a row
// each: the model a new session begins with, the language they talk in
// (independent of the UI's), the owner's standing instructions, the config
// repository with its sync state (sync, onSync: the page holds it, a
// profile.updated changes it), and whether Claude adds its attribution to
// commits and pull requests (off unless turned on here). Each row saves only
// its own field: the page read the others once, and one set elsewhere since
// must not be overwritten.
function AgentRows({
  initial,
  sync,
  onSync,
  onSaved,
}: {
  initial: Profile;
  sync: ConfigSync;
  onSync: (s: ConfigSync) => void;
  onSaved: (s: ConfigSync, repoChanged: boolean) => void;
}) {
  const { t } = useTranslation("settings");
  const modelName = useDefaultModelLabel();
  // A profile from a server before these fields lacks them: the defaults.
  const [saved, setSaved] = useState(() => agentDefaults(initial));
  const [syncBusy, setSyncBusy] = useState(false);
  // Claude's attribution while its save is in flight: the switch holds,
  // and another row's answer does not set it back.
  const attributing = useRef(false);
  const [attrBusy, setAttrBusy] = useState(false);
  const stored = (p: Profile) => {
    const a = agentDefaults(p);
    setSaved((s) =>
      attributing.current
        ? { ...a, claudeAttribution: s.claudeAttribution }
        : a,
    );
    notify({ title: t("saved"), body: "", icon: "check" });
  };

  // Claude's attribution saves on change; a refused save puts it back.
  const attribute = (on: boolean) => {
    if (attributing.current) return;
    const slot = "settings-agent-claudeAttribution-save";
    clear(slot);
    attributing.current = true;
    setAttrBusy(true);
    setSaved((s) => ({ ...s, claudeAttribution: on }));
    const done = () => {
      attributing.current = false;
      setAttrBusy(false);
    };
    updateProfile({ claudeAttribution: on }).then(
      (p) => {
        done();
        // Only its own field: the answer may predate another row's save.
        const { claudeAttribution } = agentDefaults(p);
        setSaved((s) => ({ ...s, claudeAttribution }));
      },
      (err: unknown) => {
        done();
        setSaved((s) => ({ ...s, claudeAttribution: !on }));
        showFailure(slot, { code: errorCode(err) });
      },
    );
  };

  const syncNow = () => {
    clear("settings-sync");
    setSyncBusy(true);
    syncConfigRepo().then(
      (s) => {
        onSync(s);
        setSyncBusy(false);
      },
      (err: unknown) => {
        showFailure("settings-sync", { code: errorCode(err) });
        setSyncBusy(false);
      },
    );
  };
  const repo = saved.configRepo;
  return (
    <div className="conn">
      <SettingRow
        label={t("defaultModel")}
        value={modelName(saved.defaultModel, t("defaultModelNone"))}
        tone={saved.defaultModel === "" ? "muted" : undefined}
        hint={t("defaultModelHint")}
        saved={saved.defaultModel}
        save={(d) => updateProfile({ defaultModel: d }).then(stored)}
        slot="settings-agent-defaultModel-save"
      >
        {({ draft, set, inputId, hintId }) => (
          <>
            <DefaultModelSelect
              id={inputId}
              noneLabel={t("defaultModelNone")}
              value={draft}
              aria-describedby={hintId}
              onChange={set}
            />
            <CompositionList value={draft} />
          </>
        )}
      </SettingRow>
      <SettingRow<AgentLanguage>
        label={t("agentLanguage")}
        value={t(languageKeys[saved.agentLanguage])}
        tone={saved.agentLanguage === "auto" ? "muted" : undefined}
        hint={t("agentLanguageHint")}
        saved={saved.agentLanguage}
        save={(d) => updateProfile({ agentLanguage: d }).then(stored)}
        slot="settings-agent-agentLanguage-save"
      >
        {({ draft, set, inputId, hintId }) => (
          <select
            id={inputId}
            className="input select"
            value={draft}
            aria-describedby={hintId}
            onChange={(e) => set(e.target.value as AgentLanguage)}
          >
            {AGENT_LANGUAGE_VALUES.map((l) => (
              <option key={l} value={l}>
                {t(languageKeys[l])}
              </option>
            ))}
          </select>
        )}
      </SettingRow>
      <SettingRow
        label={t("instructions")}
        value={
          saved.agentInstructions === ""
            ? t("instructionsNone")
            : firstLine(saved.agentInstructions)
        }
        tone={saved.agentInstructions === "" ? "muted" : undefined}
        hint={t("instructionsHint")}
        saved={saved.agentInstructions}
        dirty={(d) => normaliseInstructions(d) !== saved.agentInstructions}
        blocked={(d) => instructionBytes(d) > MAX_INSTRUCTIONS}
        save={(d) => updateProfile({ agentInstructions: d }).then(stored)}
        slot="settings-agent-agentInstructions-save"
        fieldError={(f) =>
          f.field === "agentInstructions"
            ? t("invalidInstructions", { max: formatNumber(MAX_INSTRUCTIONS) })
            : undefined
        }
      >
        {({ draft, set, invalid, inputId, hintId }) => {
          const bytes = instructionBytes(draft);
          const over = bytes > MAX_INSTRUCTIONS;
          return (
            <>
              <textarea
                id={inputId}
                className="input prose"
                rows={6}
                spellCheck
                autoFocus
                placeholder={t("instructionsPlaceholder")}
                value={draft}
                aria-describedby={`${hintId} ${inputId}-count`}
                aria-invalid={
                  over || invalid === "agentInstructions" || undefined
                }
                onChange={(e) => set(e.target.value)}
              />
              <div className="field-foot">
                {over ? (
                  <span className="err" role="alert">
                    {t("instructionsTooLong", {
                      max: formatNumber(MAX_INSTRUCTIONS),
                      over: formatNumber(bytes - MAX_INSTRUCTIONS),
                    })}
                  </span>
                ) : (
                  <span />
                )}
                <span
                  className={`count${over ? " over" : ""}`}
                  id={`${inputId}-count`}
                >
                  {t("instructionsCount", {
                    used: formatNumber(bytes),
                    max: formatNumber(MAX_INSTRUCTIONS),
                  })}
                </span>
              </div>
            </>
          );
        }}
      </SettingRow>
      <SettingRow
        label={t("configRepo")}
        value={
          repo === "" ? (
            t("notSet")
          ) : (
            <>
              <span className="mono">{repo}</span>&ensp;
              <span className={`sync${sync.state === "failed" ? " err" : ""}`}>
                {t(syncShortKeys[sync.state], {
                  commit: sync.commit?.slice(0, 7) ?? "",
                })}
              </span>
            </>
          )
        }
        tone={repo === "" ? "muted" : undefined}
        hint={t("configRepoHint")}
        saved={repo}
        dirty={(d) => d.trim() !== repo}
        save={(d) =>
          updateProfile({ configRepo: d.trim() }).then((p) => {
            stored(p);
            if (p.configSync) onSaved(p.configSync, true);
          })
        }
        slot="settings-agent-configRepo-save"
        fieldError={(f) =>
          f.field === "configRepo" ? t("invalidConfigRepo") : undefined
        }
      >
        {({ draft, set, invalid, inputId, hintId }) => (
          <>
            <input
              id={inputId}
              className="input mono"
              type="text"
              autoComplete="off"
              spellCheck={false}
              autoFocus
              placeholder={t("configRepoPlaceholder")}
              value={draft}
              aria-describedby={hintId}
              aria-invalid={invalid === "configRepo" || undefined}
              onChange={(e) => set(e.target.value)}
            />
            {repo !== "" && draft.trim() === repo && (
              <div className="row-inline">
                <ConfigSyncLine sync={sync} />
                <button
                  type="button"
                  className="btn sm"
                  disabled={syncBusy || sync.state === "syncing"}
                  onClick={syncNow}
                >
                  {t("configSyncNow")}
                </button>
              </div>
            )}
          </>
        )}
      </SettingRow>
      <SettingLine
        label={t("attributionLabel")}
        value={
          <label className="check">
            <input
              type="checkbox"
              checked={saved.claudeAttribution}
              disabled={attrBusy}
              onChange={(e) => attribute(e.target.checked)}
            />
            <span className="box" aria-hidden="true">
              <Icon name="check" />
            </span>
            <span className="grow">
              <span className="t">{t("attribution")}</span>
              <span className="d">{t("attributionHint")}</span>
            </span>
          </label>
        }
      />
    </div>
  );
}

type SecretKind = "claude_token" | "anthropic" | "opencode_provider";

// isSecret tells a stored key by its kind and, for a kind that has several
// providers, its provider.
function isSecret(key: ApiKey, kind: SecretKind, provider?: string): boolean {
  return key.kind === kind && key.provider === provider;
}

// A row's name, hint and placeholder: two providers of one kind must not
// share them.
type RowText = {
  name: "claudeToken" | "anthropicKey" | "deepseekKey" | "xiaomiKey";
  hint:
    | "claudeTokenHint"
    | "anthropicKeyHint"
    | "deepseekKeyHint"
    | "xiaomiKeyHint";
  placeholder:
    | "claudeTokenPlaceholder"
    | "anthropicKeyPlaceholder"
    | "deepseekKeyPlaceholder"
    | "xiaomiKeyPlaceholder";
};

// SecretRow is one stored secret: whether it is stored and since when, a
// field to store or replace it (empty every time it opens: a stored value is
// never shown or sent back), and its delete, which asks first. A kind that has
// several providers names the one this row is for: such a row is its kind and
// its provider together.
function SecretRow({
  kind,
  provider,
  icon,
  texts: text,
  stored,
  onChange,
}: {
  kind: SecretKind;
  provider?: string;
  icon: IconName;
  texts: RowText;
  stored?: ApiKey;
  onChange: (update: (keys: ApiKey[]) => ApiKey[]) => void;
}) {
  const { t } = useTranslation("settings");
  const [editing, setEditing] = useState(false);
  const [confirming, setConfirming] = useState(false);
  const [value, setValue] = useState("");
  const [busy, setBusy] = useState(false);
  // Only a refused value, shown below its field: any other failure goes to
  // the notices.
  const [failure, setFailure] = useState<Failure>();
  const inputId = `secret-${kind}${provider ? `-${provider}` : ""}`;
  // The row's store and removal share one notice slot: the next one takes
  // the old failure down.
  const slot = `settings-${inputId}`;

  const close = () => {
    setEditing(false);
    setValue("");
  };
  const store = (e: FormEvent) => {
    e.preventDefault();
    clear(slot);
    setBusy(true);
    setFailure(undefined);
    createApiKey({ kind, provider, value }).then(
      (key) => {
        onChange((keys) => [
          ...keys.filter((k) => !isSecret(k, kind, provider)),
          key,
        ]);
        close();
        setBusy(false);
      },
      (err: unknown) => {
        const f = failureOf(err);
        if (f.field === "value") setFailure(f);
        else showFailure(slot, { code: f.code });
        setBusy(false);
      },
    );
  };
  const remove = () => {
    if (!stored) return;
    clear(slot);
    setBusy(true);
    setFailure(undefined);
    deleteApiKey(stored.id).then(
      () => {
        onChange((keys) => keys.filter((k) => k.id !== stored.id));
        setConfirming(false);
        setBusy(false);
      },
      (err: unknown) => {
        showFailure(slot, { code: errorCode(err) });
        setConfirming(false);
        setBusy(false);
      },
    );
  };

  return (
    <div className="conn-row" aria-label={t(text.name)} role="group">
      <div className="conn-main">
        <span className="ic">
          <Icon name={icon} />
        </span>
        <div className="grow">
          <div className="nm">{t(text.name)}</div>
          <div className="ds">
            {stored
              ? t("storedSince", {
                  date: formatDateTime(new Date(stored.createdAt)),
                })
              : t(text.hint)}
          </div>
        </div>
        <span
          className={`label-pill ${stored ? "pill-ok" : "pill-mute"}`}
          role="status"
        >
          {stored ? t("stored") : t("notStored")}
        </span>
        {!editing && !confirming && (
          <div className="acts">
            <button
              type="button"
              className="btn sm"
              disabled={busy}
              onClick={() => {
                setFailure(undefined);
                setEditing(true);
              }}
            >
              {stored ? t("replace") : t("add")}
            </button>
            {stored && (
              <button
                type="button"
                className="btn sm ghost"
                disabled={busy}
                onClick={() => setConfirming(true)}
              >
                {t("remove")}
              </button>
            )}
          </div>
        )}
      </div>
      {editing && (
        <form className="conn-edit" onSubmit={store}>
          <label className="sr" htmlFor={inputId}>
            {t(text.name)}
          </label>
          <div className="row-inline">
            <input
              id={inputId}
              className="input mono"
              type="password"
              autoComplete="off"
              spellCheck={false}
              placeholder={t(text.placeholder)}
              value={value}
              aria-invalid={failure?.field === "value" || undefined}
              onChange={(e) => setValue(e.target.value)}
              autoFocus
            />
            <button
              type="submit"
              className="btn primary sm"
              disabled={busy || value.trim() === ""}
            >
              {busy ? t("storing") : t("storeAction")}
            </button>
            <button
              type="button"
              className="btn sm ghost"
              onClick={() => {
                setFailure(undefined);
                close();
              }}
            >
              {t("cancel")}
            </button>
          </div>
          <span className="hint">{t("secretHint")}</span>
        </form>
      )}
      {confirming && stored && (
        <div className="confirm" role="alertdialog" aria-label={t(text.name)}>
          {t("confirmRemove", { what: t(text.name) })}
          <div className="row-inline">
            <button
              type="button"
              className="btn sm danger"
              disabled={busy}
              onClick={remove}
            >
              {busy ? t("removing") : t("remove")}
            </button>
            <button
              type="button"
              className="btn sm ghost"
              onClick={() => setConfirming(false)}
            >
              {t("cancel")}
            </button>
          </div>
        </div>
      )}
      {failure && (
        <p className="page-error" role="alert">
          {t("invalidSecret", { max: formatNumber(MAX_SECRET) })}
        </p>
      )}
    </div>
  );
}
