import {
  useCallback,
  useEffect,
  useRef,
  useState,
  type FormEvent,
  type ReactNode,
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
import { NotificationsSection } from "../notifications/NotificationsSection";
import { clear, notify, show } from "../notify";
import { Icon, type IconName } from "../shell";
import { ApiTokens } from "./ApiTokens";
import { DefaultModelField } from "./DefaultModelField";
import { GitHubRow } from "./GitHubRow";
import { Harnesses } from "./Harnesses";
import { Page } from "./Page";
import { SandboxSection } from "./SandboxSection";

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
// harnesses, and the read-only API tokens.
// connectionsRev counts the app stream's connections.updated frames: each
// one reads the connections again. profileRev counts its profile.updated
// frames: each one reads the profile again for the config sync state (the
// forms keep what is being edited).
export function SettingsPage({
  sandbox,
  nav,
  onBack,
  connectionsRev = 0,
  profileRev = 0,
}: {
  // sandbox: the one sandbox, as the app stream keeps it.
  sandbox?: Sandbox;
  nav: ReactNode;
  onBack?: () => void;
  connectionsRev?: number;
  profileRev?: number;
}) {
  const { t } = useTranslation("settings");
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
        if (live && asked === syncSeq.current) setSync(p.configSync);
      },
      () => undefined,
    );
    return () => {
      live = false;
    };
  }, [profileRev, reread, setSync]);

  const setKeys = (update: (keys: ApiKey[]) => ApiKey[]) =>
    setLoaded((l) => (l.kind === "ready" ? { ...l, keys: update(l.keys) } : l));
  const onConnected = useCallback((github: GitHubConnection) => {
    setLoaded((l) => (l.kind === "ready" ? { ...l, github } : l));
    setRefetch((n) => n + 1);
  }, []);
  const onChanged = useCallback(() => setRefetch((n) => n + 1), []);

  return (
    <Page
      title={t("title")}
      lead={t("lead")}
      nav={nav}
      onBack={onBack}
      sandbox={sandbox}
    >
      {loaded.kind === "failed" && (
        <p className="page-error" role="alert">
          {t("loadFailed")} {t(loaded.code, { ns: "errors" })}
        </p>
      )}
      {loaded.kind === "ready" && (
        <>
          <section className="set-sec" aria-labelledby="set-profile">
            <div>
              <h2 id="set-profile">{t("profile")}</h2>
              <p className="sec-hint">{t("profileHint")}</p>
            </div>
            <ProfileForm initial={loaded.profile} />
          </section>
          <section className="set-sec" aria-labelledby="set-agent">
            <div>
              <h2 id="set-agent">{t("agent")}</h2>
              <p className="sec-hint">{t("agentHint")}</p>
            </div>
            <AgentForm
              initial={loaded.profile}
              sync={loaded.profile.configSync}
              onSync={setSync}
              onSaved={onSaved}
            />
          </section>
          <NotificationsSection initial={loaded.profile} />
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
            </div>
          </section>
          <section className="set-sec" aria-labelledby="set-sandbox">
            <div>
              <h2 id="set-sandbox">{t("sandbox")}</h2>
              <p className="sec-hint">{t("sandboxHint")}</p>
            </div>
            <SandboxSection sandbox={sandbox} />
          </section>
          <section className="set-sec" aria-labelledby="set-harnesses">
            <div>
              <h2 id="set-harnesses">{t("harnesses")}</h2>
              <p className="sec-hint">{t("harnessesHint")}</p>
            </div>
            <Harnesses />
          </section>
          <section className="set-sec" aria-labelledby="set-tokens">
            <div>
              <h2 id="set-tokens">{t("tokens")}</h2>
              <p className="sec-hint">{t("tokensHint")}</p>
            </div>
            <ApiTokens />
          </section>
        </>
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

// ProfileForm edits the git identity. It says when only half of it is set:
// sessions then get none.
function ProfileForm({ initial }: { initial: Profile }) {
  const { t } = useTranslation("settings");
  const [saved, setSaved] = useState(initial);
  const [name, setName] = useState(initial.gitName);
  const [email, setEmail] = useState(initial.gitEmail);
  const [busy, setBusy] = useState(false);
  // Only a field's refusal: any other failure goes to the notices.
  const [failure, setFailure] = useState<Failure>();

  const dirty =
    name.trim() !== saved.gitName || email.trim() !== saved.gitEmail;
  // An edit is a new draft: the last save's failure goes.
  const edit = (set: (v: string) => void, v: string) => {
    clear("settings-profile-save");
    set(v);
  };
  const submit = (e: FormEvent) => {
    e.preventDefault();
    clear("settings-profile-save");
    setBusy(true);
    setFailure(undefined);
    updateProfile({ gitName: name, gitEmail: email }).then(
      (p) => {
        setSaved(p);
        setName(p.gitName);
        setEmail(p.gitEmail);
        setBusy(false);
        notify({ title: t("saved"), body: "", icon: "check" });
      },
      (err: unknown) => {
        const f = failureOf(err);
        if (f.field === "gitName" || f.field === "gitEmail") setFailure(f);
        else
          show("settings-profile-save", {
            title: t("actionFailed", { ns: "notify" }),
            body: t(f.code, { ns: "errors" }),
            icon: "alert",
            error: true,
          });
        setBusy(false);
      },
    );
  };
  const half = (saved.gitName === "") !== (saved.gitEmail === "");
  return (
    <form onSubmit={submit} aria-label={t("profile")}>
      <div className="field">
        <label htmlFor="git-name">{t("gitName")}</label>
        <input
          id="git-name"
          className="input"
          type="text"
          autoComplete="off"
          placeholder={t("gitNamePlaceholder")}
          value={name}
          aria-invalid={failure?.field === "gitName" || undefined}
          onChange={(e) => edit(setName, e.target.value)}
        />
        {failure?.field === "gitName" && (
          <span className="err" role="alert">
            {t("invalidGitName")}
          </span>
        )}
      </div>
      <div className="field">
        <label htmlFor="git-email">{t("gitEmail")}</label>
        <input
          id="git-email"
          className="input"
          type="text"
          inputMode="email"
          autoComplete="off"
          placeholder={t("gitEmailPlaceholder")}
          value={email}
          aria-invalid={failure?.field === "gitEmail" || undefined}
          onChange={(e) => edit(setEmail, e.target.value)}
        />
        {failure?.field === "gitEmail" && (
          <span className="err" role="alert">
            {t("invalidGitEmail")}
          </span>
        )}
      </div>
      <div className="row-inline">
        <button type="submit" className="btn" disabled={busy || !dirty}>
          {busy ? t("saving") : t("save")}
        </button>
        {half && !dirty && (
          <span className="form-status" role="status">
            {t("identityHalf")}
          </span>
        )}
      </div>
    </form>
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
export function instructionBytes(text: string): number {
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

// AgentForm edits how the agents of new sessions work with the owner: the
// model a new session begins with, the language they talk in (independent of the UI's), the owner's standing
// instructions, and whether Claude adds its attribution to commits and pull
// requests (off unless turned on here), and the config repository with its
// sync state (sync, onSync: the page holds it, a profile.updated changes it).
function AgentForm({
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
  // A profile from a server before these fields lacks them: the defaults.
  const [saved, setSaved] = useState(() => agentDefaults(initial));
  const [model, setModel] = useState(saved.defaultModel);
  const [language, setLanguage] = useState(saved.agentLanguage);
  const [text, setText] = useState(saved.agentInstructions);
  const [attribution, setAttribution] = useState(saved.claudeAttribution);
  const [repo, setRepo] = useState(saved.configRepo);
  const [busy, setBusy] = useState(false);
  // Only a refusal of the instructions or the config repository, shown at
  // its field: any other failure goes to the notices.
  const [failure, setFailure] = useState<Failure>();
  const [syncBusy, setSyncBusy] = useState(false);

  const bytes = instructionBytes(text);
  const over = bytes > MAX_INSTRUCTIONS;
  const repoDirty = repo.trim() !== saved.configRepo;
  const dirty =
    model !== saved.defaultModel ||
    language !== saved.agentLanguage ||
    normaliseInstructions(text) !== saved.agentInstructions ||
    attribution !== saved.claudeAttribution ||
    repoDirty;
  const syncNow = () => {
    clear("settings-sync");
    setSyncBusy(true);
    syncConfigRepo().then(
      (s) => {
        onSync(s);
        setSyncBusy(false);
      },
      (err: unknown) => {
        show("settings-sync", {
          title: t("actionFailed", { ns: "notify" }),
          body: t(errorCode(err), { ns: "errors" }),
          icon: "alert",
          error: true,
        });
        setSyncBusy(false);
      },
    );
  };
  const submit = (e: FormEvent) => {
    e.preventDefault();
    // Enter in a text field submits even when Save is disabled.
    if (!dirty || busy || over) return;
    clear("settings-agent-save");
    setBusy(true);
    setFailure(undefined);
    // The default model only when changed here: the page read it once, and
    // a save of another field must not overwrite one set elsewhere since.
    // The config repository likewise.
    updateProfile({
      ...(model !== saved.defaultModel && { defaultModel: model }),
      agentLanguage: language,
      agentInstructions: text,
      claudeAttribution: attribution,
      ...(repoDirty && { configRepo: repo.trim() }),
    }).then(
      (p) => {
        const a = agentDefaults(p);
        setSaved(a);
        setModel(a.defaultModel);
        setLanguage(a.agentLanguage);
        setText(a.agentInstructions);
        setAttribution(a.claudeAttribution);
        setRepo(a.configRepo);
        if (p.configSync) onSaved(p.configSync, repoDirty);
        setBusy(false);
        notify({ title: t("saved"), body: "", icon: "check" });
      },
      (err: unknown) => {
        // A field with an error of its own keeps it there; any other
        // failure goes to the notices.
        const f = failureOf(err);
        if (f.field === "agentInstructions" || f.field === "configRepo") {
          setFailure(f);
        } else {
          show("settings-agent-save", {
            title: t("actionFailed", { ns: "notify" }),
            body: t(f.code, { ns: "errors" }),
            icon: "alert",
            error: true,
          });
        }
        setBusy(false);
      },
    );
  };
  return (
    <form onSubmit={submit} aria-label={t("agent")}>
      <DefaultModelField
        id="agent-default-model"
        label={t("defaultModel")}
        hint={t("defaultModelHint")}
        noneLabel={t("defaultModelNone")}
        value={model}
        onChange={setModel}
      />
      <div className="field">
        <label htmlFor="agent-language">{t("agentLanguage")}</label>
        <select
          id="agent-language"
          className="input select"
          value={language}
          aria-describedby="agent-language-hint"
          onChange={(e) => setLanguage(e.target.value as AgentLanguage)}
        >
          {AGENT_LANGUAGE_VALUES.map((l) => (
            <option key={l} value={l}>
              {t(languageKeys[l])}
            </option>
          ))}
        </select>
        <span className="hint" id="agent-language-hint">
          {t("agentLanguageHint")}
        </span>
      </div>
      <div className="field">
        <label htmlFor="agent-instructions">{t("instructions")}</label>
        <textarea
          id="agent-instructions"
          className="input prose"
          rows={6}
          spellCheck
          placeholder={t("instructionsPlaceholder")}
          value={text}
          aria-describedby="agent-instructions-hint agent-instructions-count"
          aria-invalid={
            over || failure?.field === "agentInstructions" || undefined
          }
          onChange={(e) => {
            setText(e.target.value);
            if (failure?.field === "agentInstructions") setFailure(undefined);
          }}
        />
        <div className="field-foot">
          <span className="hint" id="agent-instructions-hint">
            {t("instructionsHint")}
          </span>
          <span
            className={`count${over ? " over" : ""}`}
            id="agent-instructions-count"
          >
            {t("instructionsCount", {
              used: formatNumber(bytes),
              max: formatNumber(MAX_INSTRUCTIONS),
            })}
          </span>
        </div>
        {over && (
          <span className="err" role="alert">
            {t("instructionsTooLong", {
              max: formatNumber(MAX_INSTRUCTIONS),
              over: formatNumber(bytes - MAX_INSTRUCTIONS),
            })}
          </span>
        )}
        {!over && failure?.field === "agentInstructions" && (
          <span className="err" role="alert">
            {t("invalidInstructions", { max: formatNumber(MAX_INSTRUCTIONS) })}
          </span>
        )}
      </div>
      <div className="field">
        <label htmlFor="agent-config-repo">{t("configRepo")}</label>
        <input
          id="agent-config-repo"
          className="input mono"
          type="text"
          autoComplete="off"
          spellCheck={false}
          placeholder={t("configRepoPlaceholder")}
          value={repo}
          aria-describedby="agent-config-repo-hint"
          aria-invalid={failure?.field === "configRepo" || undefined}
          onChange={(e) => {
            setRepo(e.target.value);
            if (failure?.field === "configRepo") setFailure(undefined);
          }}
        />
        <span className="hint" id="agent-config-repo-hint">
          {t("configRepoHint")}
        </span>
        {failure?.field === "configRepo" && (
          <span className="err" role="alert">
            {t("invalidConfigRepo")}
          </span>
        )}
        {saved.configRepo !== "" && !repoDirty && (
          <div className="row-inline">
            <ConfigSyncLine sync={sync} />
            <button
              type="button"
              className="btn sm"
              disabled={syncBusy || sync.state === "syncing" || repoDirty}
              onClick={syncNow}
            >
              {t("configSyncNow")}
            </button>
          </div>
        )}
      </div>
      <div className="field">
        <label className="check">
          <input
            type="checkbox"
            checked={attribution}
            onChange={(e) => setAttribution(e.target.checked)}
          />
          <span className="box" aria-hidden="true">
            <Icon name="check" />
          </span>
          <span className="grow">
            <span className="t">{t("attribution")}</span>
            <span className="d">{t("attributionHint")}</span>
          </span>
        </label>
      </div>
      <div className="row-inline">
        <button type="submit" className="btn" disabled={busy || !dirty || over}>
          {busy ? t("saving") : t("save")}
        </button>
      </div>
    </form>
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
  name: "claudeToken" | "anthropicKey" | "deepseekKey";
  hint: "claudeTokenHint" | "anthropicKeyHint" | "deepseekKeyHint";
  placeholder:
    | "claudeTokenPlaceholder"
    | "anthropicKeyPlaceholder"
    | "deepseekKeyPlaceholder";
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
  const failed = (code: ErrorCode) =>
    show(slot, {
      title: t("actionFailed", { ns: "notify" }),
      body: t(code, { ns: "errors" }),
      icon: "alert",
      error: true,
    });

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
        else failed(f.code);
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
        failed(errorCode(err));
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
