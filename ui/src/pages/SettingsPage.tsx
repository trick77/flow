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
  updateProfile,
} from "../api";
import {
  AGENT_LANGUAGE_VALUES,
  type AgentLanguage,
  type ApiKey,
  type ErrorCode,
  type GitHubConnection,
  type Profile,
} from "../api/types.gen";
import { formatDateTime, formatNumber } from "../i18n/format";
import { Icon, type IconName } from "../shell";
import { GitHubRow } from "./GitHubRow";
import { Page } from "./Page";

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
// only as stored or not, never as their values).
// connectionsRev counts the app stream's connections.updated frames: each
// one reads the connections again.
export function SettingsPage({
  nav,
  onBack,
  connectionsRev = 0,
}: {
  nav: ReactNode;
  onBack?: () => void;
  connectionsRev?: number;
}) {
  const { t } = useTranslation("settings");
  const [loaded, setLoaded] = useState<Loaded>({ kind: "loading" });
  // Bumped to read the connections again after an action of this page.
  const [refetch, setRefetch] = useState(0);

  useEffect(() => {
    let live = true;
    Promise.all([getProfile(), getConnections()]).then(
      ([profile, connections]) => {
        if (live) {
          setLoaded({
            kind: "ready",
            profile,
            keys: connections.apiKeys,
            github: connections.github,
          });
        }
      },
      (err: unknown) => {
        if (live) setLoaded({ kind: "failed", code: errorCode(err) });
      },
    );
    return () => {
      live = false;
    };
  }, []);

  // A later read changes only the connections; a failed one keeps what is
  // shown (the stream or the next action reads again).
  const first = useRef(true);
  useEffect(() => {
    if (first.current) {
      first.current = false;
      return;
    }
    let live = true;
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

  const setKeys = (update: (keys: ApiKey[]) => ApiKey[]) =>
    setLoaded((l) => (l.kind === "ready" ? { ...l, keys: update(l.keys) } : l));
  const onConnected = useCallback((github: GitHubConnection) => {
    setLoaded((l) => (l.kind === "ready" ? { ...l, github } : l));
    setRefetch((n) => n + 1);
  }, []);
  const onChanged = useCallback(() => setRefetch((n) => n + 1), []);

  return (
    <Page title={t("title")} lead={t("lead")} nav={nav} onBack={onBack}>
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
            <AgentForm initial={loaded.profile} />
          </section>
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
                stored={loaded.keys.find((k) => isSecret(k, "claude_token"))}
                onChange={setKeys}
              />
              <SecretRow
                kind="anthropic"
                icon="key"
                stored={loaded.keys.find((k) => isSecret(k, "anthropic"))}
                onChange={setKeys}
              />
              <SecretRow
                kind="opencode_provider"
                provider="deepseek"
                icon="key"
                stored={loaded.keys.find((k) =>
                  isSecret(k, "opencode_provider", "deepseek"),
                )}
                onChange={setKeys}
              />
            </div>
          </section>
        </>
      )}
    </Page>
  );
}

// ProfileForm edits the git identity. It says when only half of it is set:
// sessions then get none.
function ProfileForm({ initial }: { initial: Profile }) {
  const { t } = useTranslation("settings");
  const [saved, setSaved] = useState(initial);
  const [name, setName] = useState(initial.gitName);
  const [email, setEmail] = useState(initial.gitEmail);
  const [busy, setBusy] = useState(false);
  const [done, setDone] = useState(false);
  const [failure, setFailure] = useState<{ field?: string; code: ErrorCode }>();

  const dirty =
    name.trim() !== saved.gitName || email.trim() !== saved.gitEmail;
  const submit = (e: FormEvent) => {
    e.preventDefault();
    setBusy(true);
    setDone(false);
    setFailure(undefined);
    updateProfile({ gitName: name, gitEmail: email }).then(
      (p) => {
        setSaved(p);
        setName(p.gitName);
        setEmail(p.gitEmail);
        setBusy(false);
        setDone(true);
      },
      (err: unknown) => {
        setFailure({
          field: err instanceof ApiError ? err.field : undefined,
          code: errorCode(err),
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
          onChange={(e) => {
            setName(e.target.value);
            setDone(false);
          }}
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
          onChange={(e) => {
            setEmail(e.target.value);
            setDone(false);
          }}
        />
        {failure?.field === "gitEmail" && (
          <span className="err" role="alert">
            {t("invalidGitEmail")}
          </span>
        )}
      </div>
      {failure &&
        failure.field !== "gitName" &&
        failure.field !== "gitEmail" && (
          <p className="page-error" role="alert">
            {t(failure.code, { ns: "errors" })}
          </p>
        )}
      <div className="row-inline">
        <button type="submit" className="btn" disabled={busy || !dirty}>
          {busy ? t("saving") : t("save")}
        </button>
        {done && !dirty && (
          <span className="form-status ok" role="status">
            {t("saved")}
          </span>
        )}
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
export const MAX_INSTRUCTIONS = 4000;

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
  "agentLanguage" | "agentInstructions" | "claudeAttribution"
>;

// agentDefaults is the agent part of a profile, defaults for what it lacks.
function agentDefaults(p: Partial<AgentFields>): AgentFields {
  return {
    agentLanguage: p.agentLanguage ?? "auto",
    agentInstructions: p.agentInstructions ?? "",
    claudeAttribution: p.claudeAttribution ?? false,
  };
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
// language they talk in (independent of the UI's), the owner's standing
// instructions, and whether Claude adds its attribution to commits and pull
// requests (off unless turned on here).
function AgentForm({ initial }: { initial: Profile }) {
  const { t } = useTranslation("settings");
  // A profile from a server before these fields lacks them: the defaults.
  const [saved, setSaved] = useState(() => agentDefaults(initial));
  const [language, setLanguage] = useState(saved.agentLanguage);
  const [text, setText] = useState(saved.agentInstructions);
  const [attribution, setAttribution] = useState(saved.claudeAttribution);
  const [busy, setBusy] = useState(false);
  const [done, setDone] = useState(false);
  const [failure, setFailure] = useState<{ field?: string; code: ErrorCode }>();

  const bytes = instructionBytes(text);
  const over = bytes > MAX_INSTRUCTIONS;
  const dirty =
    language !== saved.agentLanguage ||
    normaliseInstructions(text) !== saved.agentInstructions ||
    attribution !== saved.claudeAttribution;
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (over) return;
    setBusy(true);
    setDone(false);
    setFailure(undefined);
    updateProfile({
      agentLanguage: language,
      agentInstructions: text,
      claudeAttribution: attribution,
    }).then(
      (p) => {
        const a = agentDefaults(p);
        setSaved(a);
        setLanguage(a.agentLanguage);
        setText(a.agentInstructions);
        setAttribution(a.claudeAttribution);
        setBusy(false);
        setDone(true);
      },
      (err: unknown) => {
        setFailure({
          field: err instanceof ApiError ? err.field : undefined,
          code: errorCode(err),
        });
        setBusy(false);
      },
    );
  };
  const edited = () => setDone(false);
  // The language and the attribution share the error below the form: a change to either clears it, as the
  // textarea clears its own.
  const editedOther = () => {
    if (failure && failure.field !== "agentInstructions") setFailure(undefined);
    edited();
  };
  return (
    <form onSubmit={submit} aria-label={t("agent")}>
      <div className="field">
        <label htmlFor="agent-language">{t("agentLanguage")}</label>
        <select
          id="agent-language"
          className="input select"
          value={language}
          aria-describedby="agent-language-hint"
          onChange={(e) => {
            setLanguage(e.target.value as AgentLanguage);
            editedOther();
          }}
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
            edited();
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
        <label className="check">
          <input
            type="checkbox"
            checked={attribution}
            onChange={(e) => {
              setAttribution(e.target.checked);
              editedOther();
            }}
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
      {failure && failure.field !== "agentInstructions" && (
        <p className="page-error" role="alert">
          {t(failure.code, { ns: "errors" })}
        </p>
      )}
      <div className="row-inline">
        <button type="submit" className="btn" disabled={busy || !dirty || over}>
          {busy ? t("saving") : t("save")}
        </button>
        {done && !dirty && (
          <span className="form-status ok" role="status">
            {t("saved")}
          </span>
        )}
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

// rowKey names a row's texts: its kind alone, or the kind and its provider
// together for a kind that has several. Two providers of one kind must not
// share a name, hint and placeholder.
function rowKey(kind: SecretKind, provider?: string): string {
  return provider ? `${kind}:${provider}` : kind;
}

type RowText = {
  name: "claudeToken" | "anthropicKey" | "deepseekKey";
  hint: "claudeTokenHint" | "anthropicKeyHint" | "deepseekKeyHint";
  placeholder:
    | "claudeTokenPlaceholder"
    | "anthropicKeyPlaceholder"
    | "deepseekKeyPlaceholder";
};

// A row without an entry here does not render at all.
const rowText: Record<string, RowText | undefined> = {
  claude_token: {
    name: "claudeToken",
    hint: "claudeTokenHint",
    placeholder: "claudeTokenPlaceholder",
  },
  anthropic: {
    name: "anthropicKey",
    hint: "anthropicKeyHint",
    placeholder: "anthropicKeyPlaceholder",
  },
  "opencode_provider:deepseek": {
    name: "deepseekKey",
    hint: "deepseekKeyHint",
    placeholder: "deepseekKeyPlaceholder",
  },
};

// SecretRow is one stored secret: whether it is stored and since when, a
// field to store or replace it (empty every time it opens: a stored value is
// never shown or sent back), and its delete, which asks first. A kind that has
// several providers names the one this row is for: such a row is its kind and
// its provider together, and a row whose pair has no texts does not render.
export function SecretRow({
  kind,
  provider,
  icon,
  stored,
  onChange,
}: {
  kind: SecretKind;
  provider?: string;
  icon: IconName;
  stored?: ApiKey;
  onChange: (update: (keys: ApiKey[]) => ApiKey[]) => void;
}) {
  const { t } = useTranslation("settings");
  const text = rowText[rowKey(kind, provider)];
  const [editing, setEditing] = useState(false);
  const [confirming, setConfirming] = useState(false);
  const [value, setValue] = useState("");
  const [busy, setBusy] = useState(false);
  const [failure, setFailure] = useState<{ field?: string; code: ErrorCode }>();
  const inputId = `secret-${kind}${provider ? `-${provider}` : ""}`;

  // A kind and provider nobody wrote a name, hint and placeholder for would
  // show them as a row of another provider: it shows nothing instead.
  if (!text) return null;

  const close = () => {
    setEditing(false);
    setValue("");
  };
  const store = (e: FormEvent) => {
    e.preventDefault();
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
        setFailure({
          field: err instanceof ApiError ? err.field : undefined,
          code: errorCode(err),
        });
        setBusy(false);
      },
    );
  };
  const remove = () => {
    if (!stored) return;
    setBusy(true);
    setFailure(undefined);
    deleteApiKey(stored.id).then(
      () => {
        onChange((keys) => keys.filter((k) => k.id !== stored.id));
        setConfirming(false);
        setBusy(false);
      },
      (err: unknown) => {
        setFailure({ code: errorCode(err) });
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
          {failure.field === "value"
            ? t("invalidSecret", { max: formatNumber(MAX_SECRET) })
            : t(failure.code, { ns: "errors" })}
        </p>
      )}
    </div>
  );
}
