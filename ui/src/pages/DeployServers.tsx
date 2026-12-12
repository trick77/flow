import { useEffect, useRef, useState, type FormEvent } from "react";
import type { TFunction } from "i18next";
import { useTranslation } from "react-i18next";

import {
  ApiError,
  createDeployServer,
  deleteDeployServer,
  errorCode,
  listDeployServers,
} from "../api";
import type {
  DeployServerView,
  DeployTarget,
  ErrorCode,
} from "../api/types.gen";
import { formatDateTime } from "../i18n/format";
import { clear, show } from "../notify";
import { Icon } from "../shell";

type Listed =
  | { kind: "loading" }
  | { kind: "failed"; code: ErrorCode }
  | { kind: "ready"; servers: DeployServerView[] };

// labeled says whether a target is shown to carry ship.deploy=true. The agent
// checks self and not_running before the label, so those reasons say nothing
// about it: a stopped service counts as labelled only once it was deployed
// (a failed deploy must stay in sight), the agent itself never.
function labeled(target: DeployTarget): boolean {
  switch (target.reason) {
    case "self":
    case "no_label":
      return false;
    case "not_running":
      return target.lastDeploy !== undefined;
    default:
      return true;
  }
}

// reasonKeys says in words why the agent would not deploy a listed target; a
// reason not listed shows as the agent sent it.
const reasonKeys: Partial<
  Record<
    string,
    | "deployReasonNotRunning"
    | "deployReasonOutsideStacks"
    | "deployReasonFilesOutsideStack"
  >
> = {
  not_running: "deployReasonNotRunning",
  outside_stacks: "deployReasonOutsideStacks",
  files_outside_stack: "deployReasonFilesOutsideStack",
};

type ErrorKey =
  | "deployErrorTokenUnreadable"
  | "deployErrorTokenRefused"
  | "deployErrorUnreachable"
  | "deployErrorTimeout"
  | "deployErrorBadStatus"
  | "deployErrorNotAgent"
  | "deployErrorBadAnswer";

// errorKeys words the code a server could not be asked with; another code
// reads as could not be asked, with the code.
const errorKeys: Partial<Record<string, ErrorKey>> = {
  token_unreadable: "deployErrorTokenUnreadable",
  token_refused: "deployErrorTokenRefused",
  unreachable: "deployErrorUnreachable",
  timeout: "deployErrorTimeout",
  bad_status: "deployErrorBadStatus",
  not_agent: "deployErrorNotAgent",
  bad_answer: "deployErrorBadAnswer",
};

type InvalidKey =
  | "deployInvalidName"
  | "deployInvalidUrlFormat"
  | "deployInvalidUrlHttps"
  | "deployInvalidUrlHost"
  | "deployInvalidUrlPlain"
  | "deployInvalidTokenLength"
  | "deployInvalidTokenChars";

// invalidKeys words the rule a refused field broke, by field and the server's
// code; another reads as the generic invalid request.
const invalidKeys: Partial<Record<string, InvalidKey>> = {
  "name:name_format": "deployInvalidName",
  "url:url_format": "deployInvalidUrlFormat",
  "url:url_https": "deployInvalidUrlHttps",
  "url:url_host": "deployInvalidUrlHost",
  "url:url_plain": "deployInvalidUrlPlain",
  "token:token_length": "deployInvalidTokenLength",
  "token:token_chars": "deployInvalidTokenChars",
};

// serverError says why a server could not be asked, from its code.
function serverError(t: TFunction<"settings">, code: string): string {
  const key = errorKeys[code];
  return key ? t(key) : t("deployErrorOther", { code });
}

// DeployServers is the register of deploy agents: each server with what its
// agent says runs there (or why it could not be asked), its removal, which
// asks first, and the form to add one. Read once when the page loads and
// again after an add or a removal; no polling.
export function DeployServers() {
  const { t } = useTranslation("settings");
  const [listed, setListed] = useState<Listed>({ kind: "loading" });
  // Bumped to read the list again after a change (an add, a removal): an
  // answer to a read from before it is dropped.
  const [rev, setRev] = useState(0);
  // Servers removed here: a read still out when one went (the server asks
  // every agent, up to 10 s) must not bring it back.
  const gone = useRef(new Set<string>());

  useEffect(() => {
    let live = true;
    listDeployServers().then(
      (answer) => {
        if (live)
          setListed({
            kind: "ready",
            servers: answer.servers.filter(
              (s) => !gone.current.has(s.server.id),
            ),
          });
      },
      (err: unknown) => {
        if (live) setListed({ kind: "failed", code: errorCode(err) });
      },
    );
    return () => {
      live = false;
    };
  }, [rev]);

  const removed = (id: string) => {
    gone.current.add(id);
    setListed((l) =>
      l.kind === "ready"
        ? { ...l, servers: l.servers.filter((s) => s.server.id !== id) }
        : l,
    );
    setRev((n) => n + 1);
  };

  return (
    <div className="dep">
      {listed.kind === "failed" && (
        <p className="page-error" role="alert">
          {t("deployLoadFailed")} {t(listed.code, { ns: "errors" })}
        </p>
      )}
      <div className="conn">
        {listed.kind === "ready" &&
          (listed.servers.length === 0 ? (
            <p className="conn-row tok-empty">{t("deployEmpty")}</p>
          ) : (
            listed.servers.map((s) => (
              <ServerRow key={s.server.id} view={s} onRemoved={removed} />
            ))
          ))}
        <AddServer onAdded={() => setRev((n) => n + 1)} />
      </div>
    </div>
  );
}

// ServerRow is one server: its name, URL, the agent's host and version, what
// runs there (services without the ship label only counted) or why it could
// not be asked, and its removal.
function ServerRow({
  view,
  onRemoved,
}: {
  view: DeployServerView;
  onRemoved: (id: string) => void;
}) {
  const { t } = useTranslation("settings");
  const [confirming, setConfirming] = useState(false);
  const [busy, setBusy] = useState(false);
  const { server } = view;
  const listed = view.targets.filter(labeled);
  const unlabeled = view.targets.length - listed.length;
  const meta = [
    view.host,
    view.agentVersion
      ? t("deployAgent", { version: view.agentVersion })
      : undefined,
  ].filter((m): m is string => !!m);

  const remove = () => {
    const slot = `deploy-remove-${server.id}`;
    clear(slot);
    setBusy(true);
    deleteDeployServer(server.id).then(
      () => onRemoved(server.id),
      (err: unknown) => {
        show(slot, {
          title: t("actionFailed", { ns: "notify" }),
          body: t(errorCode(err), { ns: "errors" }),
          icon: "alert",
          error: true,
        });
        setConfirming(false);
        setBusy(false);
      },
    );
  };

  return (
    <div className="conn-row" aria-label={server.name} role="group">
      <div className="conn-main">
        <span className="ic">
          <Icon name="stack" />
        </span>
        <div className="grow">
          <div className="nm">{server.name}</div>
          <div className="ds dep-url" title={server.url}>
            {server.url}
          </div>
          {meta.length > 0 && (
            <div className="ds">{meta.join(t("deploySeparator"))}</div>
          )}
        </div>
        {!confirming && (
          <div className="acts">
            <button
              type="button"
              className="btn sm ghost"
              disabled={busy}
              onClick={() => setConfirming(true)}
            >
              {t("deployRemove")}
            </button>
          </div>
        )}
      </div>
      {confirming && (
        <div className="confirm" role="alertdialog" aria-label={server.name}>
          {t("confirmRemoveServer", { name: server.name })}
          <div className="row-inline">
            <button
              type="button"
              className="btn sm danger"
              disabled={busy}
              onClick={remove}
            >
              {busy ? t("deployRemoving") : t("deployRemove")}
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
      {view.error !== undefined ? (
        <p className="page-error" role="alert">
          {serverError(t, view.error)}
        </p>
      ) : (
        <>
          {listed.length === 0 ? (
            <p className="dep-none">{t("deployNoTargets")}</p>
          ) : (
            <ul className="dep-targets" aria-label={server.name}>
              {listed.map((target) => (
                <TargetRow
                  key={`${target.project}/${target.service}/${target.container}`}
                  target={target}
                />
              ))}
            </ul>
          )}
          {unlabeled > 0 && (
            <p className="dep-none">
              {t("deployUnlabeled", { count: unlabeled })}
            </p>
          )}
        </>
      )}
    </div>
  );
}

// TargetRow is one compose service on a server: its image and version, its
// state, and why the agent would not deploy it or how its last deploy went.
function TargetRow({ target }: { target: DeployTarget }) {
  const { t } = useTranslation("settings");
  const sep = t("deploySeparator");
  const state = target.health
    ? `${target.state}${sep}${target.health}`
    : target.state;
  const reason = target.reason ?? "";
  const notes: string[] = [];
  if (!target.deployable) {
    const key = reasonKeys[reason];
    notes.push(t("deployNotDeployable", { reason: key ? t(key) : reason }));
  }
  const last = target.lastDeploy;
  if (last) {
    notes.push(
      last.endedAt
        ? t("deployLast", {
            state: last.state,
            time: formatDateTime(new Date(last.endedAt)),
          })
        : t("deployLastRunning", { state: last.state }),
    );
  }
  return (
    <li className="dep-t">
      <span className="dep-t-nm">
        {target.project}/{target.service}
      </span>
      <span className="dep-t-img" title={target.image}>
        {target.image}
      </span>
      <span className="dep-t-ver">
        {target.version ?? t("deployNoVersion")}
      </span>
      <span className="dep-t-st">{state}</span>
      {notes.length > 0 && (
        <span className="dep-t-note">{notes.join(sep)}</span>
      )}
    </li>
  );
}

type Field = "name" | "url" | "token";
const FIELDS: readonly Field[] = ["name", "url", "token"];

// Refused is a refused add: the message and the field it belongs to; none
// puts it under the form.
type Refused = { field?: Field; message: string };

// AddServer is the form to register a deploy agent: name, URL and token
// (write-only, never shown again). A refused field gets the rule it broke,
// worded from the server's code, below it; a failure without a field goes to
// the notices.
function AddServer({ onAdded }: { onAdded: () => void }) {
  const { t } = useTranslation("settings");
  const [draft, setDraft] = useState<Record<Field, string>>({
    name: "",
    url: "",
    token: "",
  });
  const [busy, setBusy] = useState(false);
  const [refused, setRefused] = useState<Refused>();
  const slot = "deploy-add";

  const set = (field: Field, value: string) => {
    setDraft((d) => ({ ...d, [field]: value }));
    setRefused(undefined);
  };
  const empty = FIELDS.some((f) => draft[f].trim() === "");

  const add = (e: FormEvent) => {
    e.preventDefault();
    if (empty || busy) return;
    clear(slot);
    setBusy(true);
    setRefused(undefined);
    createDeployServer({
      name: draft.name.trim(),
      url: draft.url.trim(),
      token: draft.token,
    }).then(
      () => {
        setDraft({ name: "", url: "", token: "" });
        setBusy(false);
        onAdded();
      },
      (err: unknown) => {
        setBusy(false);
        const code = errorCode(err);
        if (code === "conflict") {
          setRefused({ field: "name", message: t("deployNameTaken") });
          return;
        }
        if (code === "invalid_request" && err instanceof ApiError) {
          const field = FIELDS.find((f) => f === err.field);
          const key = field && invalidKeys[`${field}:${err.detailCode}`];
          setRefused({
            field,
            message: key ? t(key) : t(code, { ns: "errors" }),
          });
          return;
        }
        show(slot, {
          title: t("actionFailed", { ns: "notify" }),
          body: t(code, { ns: "errors" }),
          icon: "alert",
          error: true,
        });
      },
    );
  };

  const input = (field: Field) => {
    const id = `deploy-${field}`;
    const message = refused?.field === field ? refused.message : undefined;
    const bad = message !== undefined;
    return (
      <div key={field} className={`field dep-f dep-f-${field}`}>
        <label htmlFor={id}>
          {t(
            field === "name"
              ? "deployName"
              : field === "url"
                ? "deployUrl"
                : "deployToken",
          )}
        </label>
        <input
          id={id}
          className={field === "name" ? "input" : "input mono"}
          type={field === "token" ? "password" : "text"}
          inputMode={field === "url" ? "url" : undefined}
          autoComplete="off"
          spellCheck={false}
          placeholder={t(
            field === "name"
              ? "deployNamePlaceholder"
              : field === "url"
                ? "deployUrlPlaceholder"
                : "deployTokenPlaceholder",
          )}
          value={draft[field]}
          aria-invalid={bad || undefined}
          aria-describedby={bad ? `${id}-err` : undefined}
          onChange={(e) => set(field, e.target.value)}
        />
        {bad && (
          <span className="err" id={`${id}-err`} role="alert">
            {message}
          </span>
        )}
      </div>
    );
  };

  return (
    <form
      className="conn-row dep-add"
      aria-label={t("deployNew")}
      onSubmit={add}
    >
      <div className="nm">{t("deployNew")}</div>
      <div className="dep-form">
        {FIELDS.map(input)}
        <button
          type="submit"
          className="btn primary sm dep-submit"
          disabled={empty || busy}
        >
          {busy ? t("deployAdding") : t("deployAdd")}
        </button>
      </div>
      {refused && refused.field === undefined && (
        <p className="page-error" role="alert">
          {refused.message}
        </p>
      )}
    </form>
  );
}
