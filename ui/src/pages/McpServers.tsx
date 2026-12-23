import { useEffect, useId, useState, type FormEvent } from "react";
import { useTranslation } from "react-i18next";

import {
  ApiError,
  createMcpServer,
  deleteMcpServer,
  errorCode,
  listMcpServers,
  listProjects,
  updateMcpServer,
} from "../api";
import type {
  ErrorCode,
  McpConnectionStatus,
  McpServer,
  McpServerHeaderInput,
} from "../api/types.gen";
import { formatDateTime, formatList } from "../i18n/format";
import { clear, showFailure } from "../notify";
import { Icon } from "../shell";

type Listed =
  | { kind: "loading" }
  | { kind: "failed"; code: ErrorCode }
  | { kind: "ready"; servers: McpServer[] };

type StatusKey =
  | "statusConnected"
  | "statusFailed"
  | "statusNeedsAuth"
  | "statusPending"
  | "statusDisabled"
  | "statusUnknown";

// statusShown is a reported status in words and its pill's tone: red for a
// server the sessions cannot use (a wrong token shows as failed or
// needs-auth).
const statusShown: Record<
  McpConnectionStatus,
  { key: StatusKey; tone: "pill-ok" | "pill-err" | "pill-sun" | "pill-mute" }
> = {
  connected: { key: "statusConnected", tone: "pill-ok" },
  failed: { key: "statusFailed", tone: "pill-err" },
  "needs-auth": { key: "statusNeedsAuth", tone: "pill-err" },
  pending: { key: "statusPending", tone: "pill-sun" },
  disabled: { key: "statusDisabled", tone: "pill-mute" },
  unknown: { key: "statusUnknown", tone: "pill-mute" },
};

// McpServers is the register of central http MCP servers: each with its URL,
// its headers (a secret one only as redacted), the status a session last
// reported and the projects it is active in; its edit and removal, and the
// form to add one. Read once when the page loads; an add, edit or removal
// puts its answer in place, no polling. signalServerId, when given, names the
// server signal sessions load ("" for none) in place of the list's flag.
export function McpServers({ signalServerId }: { signalServerId?: string }) {
  const { t } = useTranslation("mcp");
  const [listed, setListed] = useState<Listed>({ kind: "loading" });
  // Project names by id, for where a server is active; an id not (yet)
  // known shows as is.
  const [names, setNames] = useState<Map<string, string>>(new Map());
  const [editing, setEditing] = useState<string | null>(null);
  const [reads, setReads] = useState(0);

  useEffect(() => {
    let live = true;
    listMcpServers().then(
      (answer) => {
        if (live) setListed({ kind: "ready", servers: answer.servers });
      },
      (err: unknown) => {
        if (live)
          setListed((l) =>
            l.kind === "ready" ? l : { kind: "failed", code: errorCode(err) },
          );
      },
    );
    return () => {
      live = false;
    };
  }, [reads]);

  useEffect(() => {
    let live = true;
    listProjects().then(
      (answer) => {
        if (live)
          setNames(new Map(answer.items.map((p) => [p.id, p.name] as const)));
      },
      () => undefined,
    );
    return () => {
      live = false;
    };
  }, []);

  const put = (server: McpServer) => {
    // No list to put it into: it is read again, and holds the saved one.
    if (listed.kind !== "ready") setReads((n) => n + 1);
    setListed((l) => {
      if (l.kind !== "ready") return l;
      const known = l.servers.some((s) => s.id === server.id);
      return {
        ...l,
        servers: known
          ? l.servers.map((s) => (s.id === server.id ? server : s))
          : [...l.servers, server],
      };
    });
  };
  const removed = (id: string) =>
    setListed((l) =>
      l.kind === "ready"
        ? { ...l, servers: l.servers.filter((s) => s.id !== id) }
        : l,
    );

  return (
    <div className="dep msrv">
      {listed.kind === "failed" && (
        <p className="page-error" role="alert">
          {t("loadFailed")} {t(listed.code, { ns: "errors" })}
        </p>
      )}
      <div className="conn">
        {listed.kind === "ready" &&
          (listed.servers.length === 0 ? (
            <p className="conn-row tok-empty">{t("empty")}</p>
          ) : (
            listed.servers.map((s) => (
              <ServerRow
                key={s.id}
                server={s}
                signalServer={
                  signalServerId === undefined
                    ? s.signalServer === true
                    : s.id === signalServerId
                }
                names={names}
                editing={editing === s.id}
                onEdit={(on) => setEditing(on ? s.id : null)}
                onSaved={(saved) => {
                  put(saved);
                  setEditing(null);
                }}
                onRemoved={removed}
              />
            ))
          ))}
        <div className="conn-row dep-add">
          <div className="nm">{t("new")}</div>
          <ServerForm onSaved={put} />
        </div>
      </div>
      <ul className="msrv-notes">
        <li>{t("noteHttp")}</li>
        <li>{t("noteProjects")}</li>
        <li>{t("noteEgress")}</li>
        <li>{t("noteRestart")}</li>
      </ul>
    </div>
  );
}

// ServerRow is one server: name, URL, headers, last reported status, where
// it is active; its edit (the form below the row) and its removal, which
// asks first.
function ServerRow({
  server,
  signalServer,
  names,
  editing,
  onEdit,
  onSaved,
  onRemoved,
}: {
  server: McpServer;
  signalServer: boolean;
  names: Map<string, string>;
  editing: boolean;
  onEdit: (on: boolean) => void;
  onSaved: (s: McpServer) => void;
  onRemoved: (id: string) => void;
}) {
  const { t } = useTranslation("mcp");
  const [confirming, setConfirming] = useState(false);
  const [busy, setBusy] = useState(false);
  const seen = server.lastSeen;
  const status = seen ? statusShown[seen.status] : undefined;
  const projects = server.projectIds.map((id) => names.get(id) ?? id);

  const remove = () => {
    const slot = `mcp-remove-${server.id}`;
    clear(slot);
    setBusy(true);
    deleteMcpServer(server.id).then(
      () => onRemoved(server.id),
      (err: unknown) => {
        showFailure(slot, { code: errorCode(err) });
        setConfirming(false);
        setBusy(false);
      },
    );
  };

  return (
    <div className="conn-row" aria-label={server.name} role="group">
      <div className="conn-main">
        <span className="ic">
          <Icon name="plug" />
        </span>
        <div className="grow">
          <div className="nm">{server.name}</div>
          <div className="ds dep-url" title={server.url}>
            {server.url}
          </div>
        </div>
        <span
          className={`label-pill ${status ? status.tone : "pill-mute"}`}
          role="status"
        >
          {status ? t(status.key) : t("notSeen")}
        </span>
        {!confirming && !editing && (
          <div className="acts">
            <button
              type="button"
              className="btn sm"
              disabled={busy}
              onClick={() => onEdit(true)}
            >
              {t("edit")}
            </button>
            <button
              type="button"
              className="btn sm ghost"
              disabled={busy}
              onClick={() => setConfirming(true)}
            >
              {t("remove")}
            </button>
          </div>
        )}
      </div>
      <div className="msrv-facts">
        {server.headers.length === 0 ? (
          <div className="ds">{t("headersNone")}</div>
        ) : (
          <ul className="msrv-hdrs" aria-label={t("headers")}>
            {server.headers.map((h) => (
              <li key={h.name}>
                {h.name}:{" "}
                {h.sensitive || h.valueRedacted ? t("redacted") : h.value}
              </li>
            ))}
          </ul>
        )}
        {seen && (
          <div className="ds">
            {t("lastSeen", { time: formatDateTime(new Date(seen.at)) })}
          </div>
        )}
        {seen?.error && <div className="ds msrv-err">{seen.error}</div>}
        {signalServer && <div className="ds">{t("signalSessions")}</div>}
        {projects.length > 0 ? (
          <div className="ds">
            {t("activeIn", { projects: formatList(projects) })}
          </div>
        ) : (
          !signalServer && <div className="ds">{t("activeNone")}</div>
        )}
      </div>
      {confirming && (
        <div className="confirm" role="alertdialog" aria-label={server.name}>
          {t("confirmRemove", { name: server.name })}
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
      {editing && (
        <div className="msrv-edit">
          <ServerForm
            server={server}
            onSaved={onSaved}
            onCancel={() => onEdit(false)}
          />
        </div>
      )}
    </div>
  );
}

// HeaderDraft is a header row of the form. stored is the name a secret had
// when the form opened: sent without a value under that name (any case), the
// server keeps the stored one.
type HeaderDraft = {
  key: number;
  name: string;
  value: string;
  sensitive: boolean;
  stored?: string;
};

// rowKeys numbers the header rows of every form: a key only has to be unique.
let rowKeys = 0;

function row(h?: Partial<HeaderDraft>): HeaderDraft {
  return { key: rowKeys++, name: "", value: "", sensitive: true, ...h };
}

// keepsSecret: the row stands for a stored secret left as it is.
function keepsSecret(h: HeaderDraft): boolean {
  return (
    h.stored !== undefined &&
    h.sensitive &&
    h.name.trim().toLowerCase() === h.stored.toLowerCase()
  );
}

// blankRow: a row with nothing typed, dropped when sent.
function blankRow(h: HeaderDraft): boolean {
  return h.name.trim() === "" && h.value === "" && h.stored === undefined;
}

const AUTHORIZATION = "authorization";

// isAuthorization: the header name the token field owns, in any case.
function isAuthorization(name: string): boolean {
  return name.trim().toLowerCase() === AUTHORIZATION;
}

// bearer is the header value for a typed token: a bare token gets the
// Bearer prefix; a value that already names a scheme ("Basic …", "token …")
// is sent as typed, a lower-case "bearer" word normalised. The stored value
// is redacted, so the owner may need another scheme than Bearer.
function bearer(token: string): string {
  const value = token.trim();
  const scheme = /^(\S+)\s+(\S.*)$/.exec(value);
  if (scheme === null) return `Bearer ${value}`;
  if (scheme[1].toLowerCase() === "bearer") return `Bearer ${scheme[2]}`;
  return value;
}

type Field = "name" | "url" | "headers";
const FIELDS: readonly Field[] = ["name", "url", "headers"];

type InvalidKey =
  | "invalidNameFormat"
  | "invalidNameReserved"
  | "invalidUrlFormat"
  | "invalidUrlScheme"
  | "invalidUrlHost"
  | "invalidUrlUserinfo"
  | "invalidUrlQuery"
  | "invalidUrlPublicIp"
  | "invalidUrlHttp"
  | "invalidUrlEgress"
  | "invalidHeaderName"
  | "invalidHeaderDuplicate"
  | "invalidHeaderValue"
  | "invalidHeaderMissing";

// invalidKeys words the rule a refused field broke, by the server's code;
// another reads as the generic invalid request.
const invalidKeys: Partial<Record<string, InvalidKey>> = {
  name_format: "invalidNameFormat",
  name_reserved: "invalidNameReserved",
  url_format: "invalidUrlFormat",
  url_scheme: "invalidUrlScheme",
  url_host: "invalidUrlHost",
  url_userinfo: "invalidUrlUserinfo",
  url_query: "invalidUrlQuery",
  url_public_ip: "invalidUrlPublicIp",
  url_http: "invalidUrlHttp",
  url_egress: "invalidUrlEgress",
  header_name: "invalidHeaderName",
  header_duplicate: "invalidHeaderDuplicate",
  header_value: "invalidHeaderValue",
  header_missing: "invalidHeaderMissing",
};

type Refused = { field?: Field; message: string };

// ServerForm adds a server, or edits the one given. The bearer token has its
// own field and becomes the secret Authorization header; a stored one opens
// in that field as "Unchanged", not as a header row. A new header row is
// secret: a key is what most of them carry. A stored secret opens empty,
// "Unchanged", and is sent without a value unless a new one is typed;
// turning it into a plain header needs the value typed, the stored one is
// never shown. The server's answer is the authority on every rule: a refused
// field gets it below, worded from its code.
function ServerForm({
  server,
  onSaved,
  onCancel,
}: {
  server?: McpServer;
  onSaved: (s: McpServer) => void;
  onCancel?: () => void;
}) {
  const { t } = useTranslation("mcp");
  const uid = useId();
  const initial = () => {
    // A secret Authorization is the token field's; a plain one stays a row,
    // its value is shown and edited as typed.
    const auth = server?.headers.find(
      (h) => h.sensitive && isAuthorization(h.name),
    );
    return {
      name: server?.name ?? "",
      url: server?.url ?? "",
      token: "",
      tokenStored: auth?.name,
      headers: server
        ? server.headers
            .filter((h) => h !== auth)
            .map((h) =>
              row({
                name: h.name,
                value: h.sensitive ? "" : (h.value ?? ""),
                sensitive: h.sensitive,
                stored: h.sensitive ? h.name : undefined,
              }),
            )
        : [row()],
    };
  };
  const [draft, setDraft] = useState(initial);
  const [busy, setBusy] = useState(false);
  const [refused, setRefused] = useState<Refused>();
  const slot = server ? `mcp-edit-${server.id}` : "mcp-add";

  const edit = (patch: Partial<typeof draft>) => {
    setDraft((d) => ({ ...d, ...patch }));
    setRefused(undefined);
  };
  const editHeader = (key: number, patch: Partial<HeaderDraft>) =>
    edit({
      headers: draft.headers.map((h) =>
        h.key === key ? { ...h, ...patch } : h,
      ),
    });
  const empty = draft.name.trim() === "" || draft.url.trim() === "";
  const typedToken = draft.token.trim() !== "";
  const hasToken = typedToken || draft.tokenStored !== undefined;
  // A row named Authorization next to a token would be refused as a
  // duplicate; flagged here, the owner sees which row it is.
  const clashes = (h: HeaderDraft) => hasToken && isAuthorization(h.name);
  const clash = draft.headers.some(clashes);

  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (empty || busy || clash) return;
    clear(slot);
    setBusy(true);
    setRefused(undefined);
    const headers: McpServerHeaderInput[] = [];
    if (typedToken) {
      headers.push({
        name: draft.tokenStored ?? "Authorization",
        value: bearer(draft.token),
        sensitive: true,
      });
    } else if (draft.tokenStored !== undefined) {
      headers.push({ name: draft.tokenStored, sensitive: true });
    }
    for (const h of draft.headers) {
      if (blankRow(h)) continue;
      headers.push(
        keepsSecret(h) && h.value === ""
          ? { name: h.name.trim(), sensitive: true }
          : { name: h.name.trim(), value: h.value, sensitive: h.sensitive },
      );
    }
    const body = { name: draft.name.trim(), url: draft.url.trim(), headers };
    (server ? updateMcpServer(server.id, body) : createMcpServer(body)).then(
      (saved) => {
        setBusy(false);
        if (!server) {
          setDraft({
            name: "",
            url: "",
            token: "",
            tokenStored: undefined,
            headers: [row()],
          });
        }
        onSaved(saved);
      },
      (err: unknown) => {
        setBusy(false);
        const code = errorCode(err);
        if (code === "conflict") {
          setRefused({ field: "name", message: t("nameTaken") });
          return;
        }
        if (code === "invalid_request" && err instanceof ApiError) {
          const field = FIELDS.find((f) => f === err.field);
          const key = err.detailCode ? invalidKeys[err.detailCode] : undefined;
          setRefused({
            field,
            message: key ? t(key) : t(code, { ns: "errors" }),
          });
          return;
        }
        showFailure(slot, { code });
      },
    );
  };

  const errOf = (field: Field) =>
    refused?.field === field ? refused.message : undefined;
  const text = (field: "name" | "url") => {
    const id = `${uid}-${field}`;
    const message = errOf(field);
    return (
      <div className={`field msrv-f-${field}`}>
        <label htmlFor={id}>{t(field)}</label>
        <input
          id={id}
          className={field === "name" ? "input" : "input mono"}
          type="text"
          inputMode={field === "url" ? "url" : undefined}
          autoComplete="off"
          spellCheck={false}
          placeholder={t(
            field === "name" ? "namePlaceholder" : "urlPlaceholder",
          )}
          value={draft[field]}
          aria-invalid={message !== undefined || undefined}
          aria-describedby={`${id}-hint`}
          onChange={(e) =>
            edit(
              field === "name"
                ? { name: e.target.value }
                : { url: e.target.value },
            )
          }
        />
        {message !== undefined ? (
          <span className="err" id={`${id}-hint`} role="alert">
            {message}
          </span>
        ) : (
          <span className="hint" id={`${id}-hint`}>
            {t(field === "name" ? "nameHint" : "urlHint")}
          </span>
        )}
      </div>
    );
  };
  const headersErr = errOf("headers");
  const tokenId = `${uid}-token`;

  return (
    <form
      className="msrv-form"
      aria-label={server ? t("editing", { name: server.name }) : t("new")}
      onSubmit={submit}
    >
      <div className="msrv-form-top">
        {text("name")}
        {text("url")}
        <div className="field msrv-f-token">
          <label htmlFor={tokenId}>{t("token")}</label>
          <div className="msrv-token">
            <input
              id={tokenId}
              className="input mono"
              type="password"
              autoComplete="off"
              spellCheck={false}
              placeholder={
                draft.tokenStored !== undefined
                  ? t("headerUnchanged")
                  : undefined
              }
              value={draft.token}
              aria-describedby={`${tokenId}-hint`}
              onChange={(e) => edit({ token: e.target.value })}
            />
            {draft.tokenStored !== undefined && (
              <button
                type="button"
                className="btn sm ghost"
                onClick={() => edit({ token: "", tokenStored: undefined })}
              >
                {t("tokenRemove")}
              </button>
            )}
          </div>
          <span className="hint" id={`${tokenId}-hint`}>
            {t("tokenHint")}
          </span>
        </div>
      </div>
      <div
        className="field msrv-f-headers"
        role="group"
        aria-labelledby={`${uid}-headers`}
      >
        <span className="label" id={`${uid}-headers`}>
          {t("headers")}
        </span>
        {draft.headers.map((h, i) => {
          const keeps = keepsSecret(h);
          // A stored secret turned plain: its value must be typed again.
          const reveal = h.stored !== undefined && !h.sensitive;
          return (
            <div key={h.key} className="msrv-h">
              <input
                className="input mono msrv-h-nm"
                type="text"
                autoComplete="off"
                spellCheck={false}
                aria-label={t("headerName")}
                aria-invalid={
                  headersErr !== undefined || clashes(h) || undefined
                }
                placeholder={t("headerNamePlaceholder")}
                value={h.name}
                onChange={(e) => editHeader(h.key, { name: e.target.value })}
              />
              <input
                className="input mono msrv-h-val"
                type={h.sensitive ? "password" : "text"}
                autoComplete="off"
                spellCheck={false}
                aria-label={t("headerValue")}
                aria-invalid={headersErr !== undefined || undefined}
                aria-describedby={reveal ? `${uid}-h${h.key}-note` : undefined}
                placeholder={
                  keeps ? t("headerUnchanged") : t("headerValuePlaceholder")
                }
                value={h.value}
                onChange={(e) => editHeader(h.key, { value: e.target.value })}
              />
              <label className="check msrv-h-sec" title={t("headerSecretHint")}>
                <input
                  type="checkbox"
                  role="switch"
                  checked={h.sensitive}
                  onChange={(e) =>
                    editHeader(h.key, { sensitive: e.target.checked })
                  }
                />
                <span className="box" aria-hidden="true">
                  <Icon name="check" />
                </span>
                <span className="t">{t("headerSecret")}</span>
              </label>
              <button
                type="button"
                className="btn sm ghost msrv-h-rm"
                aria-label={t("headerRemove", { n: i + 1 })}
                title={t("headerRemove", { n: i + 1 })}
                onClick={() =>
                  edit({
                    headers: draft.headers.filter((x) => x.key !== h.key),
                  })
                }
              >
                <Icon name="x" />
              </button>
              {reveal && (
                <span className="hint msrv-h-note" id={`${uid}-h${h.key}-note`}>
                  {t("headerRevealHint")}
                </span>
              )}
            </div>
          );
        })}
        {clash ? (
          <span className="err" role="alert">
            {t("tokenClash")}
          </span>
        ) : (
          headersErr !== undefined && (
            <span className="err" role="alert">
              {headersErr}
            </span>
          )
        )}
        <div>
          <button
            type="button"
            className="btn sm ghost"
            onClick={() => edit({ headers: [...draft.headers, row()] })}
          >
            <Icon name="plus" />
            {t("addHeader")}
          </button>
        </div>
      </div>
      <div className="row-inline msrv-form-foot">
        <button
          type="submit"
          className="btn primary sm"
          disabled={empty || busy || clash}
        >
          {server
            ? busy
              ? t("saving")
              : t("save")
            : busy
              ? t("adding")
              : t("add")}
        </button>
        {onCancel && (
          <button type="button" className="btn sm ghost" onClick={onCancel}>
            {t("cancel")}
          </button>
        )}
      </div>
      {refused && refused.field === undefined && (
        <p className="page-error" role="alert">
          {refused.message}
        </p>
      )}
    </form>
  );
}
