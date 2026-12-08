import { useEffect, useRef, useState, type FormEvent } from "react";
import { useTranslation } from "react-i18next";

import {
  ApiError,
  createApiToken,
  deleteApiToken,
  errorCode,
  listApiTokens,
} from "../api";
import type { ApiToken, ErrorCode } from "../api/types.gen";
import { formatDate, formatDateTime } from "../i18n/format";
import { clear, show } from "../notify";
import { Icon } from "../shell";
import { copyText } from "./clipboard";

// MAX_NAME is the backend's bound on a token's name, after trimming.
const MAX_NAME = 64;

type Expiry = 0 | 30 | 90;

const expiryKeys: Record<
  Expiry,
  "tokenExpires30" | "tokenExpires90" | "tokenExpiresNever"
> = {
  30: "tokenExpires30",
  90: "tokenExpires90",
  0: "tokenExpiresNever",
};
const EXPIRIES: readonly Expiry[] = [30, 90, 0];

type Listed =
  | { kind: "loading" }
  | { kind: "failed"; code: ErrorCode }
  // now is when the list was read: a token expired by then shows as such.
  | { kind: "ready"; tokens: ApiToken[]; now: number };

// Created is the token just made, with its secret: shown until Done, kept
// nowhere else.
type Created = { name: string; secret: string };

// ApiTokens is the owner's read-only API tokens: a form to create one (its
// secret shown once, right after), the list with each one's use and expiry,
// and a revoke on each, which asks first.
export function ApiTokens() {
  const { t } = useTranslation("settings");
  const [listed, setListed] = useState<Listed>({ kind: "loading" });
  const [name, setName] = useState("");
  const [expiry, setExpiry] = useState<Expiry>(90);
  const [busy, setBusy] = useState(false);
  // The field the server refused, marked invalid; why goes to the notices.
  const [invalid, setInvalid] = useState<string>();
  const [created, setCreated] = useState<Created | null>(null);

  useEffect(() => {
    let live = true;
    listApiTokens().then(
      (tokens) => {
        if (live) setListed({ kind: "ready", tokens, now: Date.now() });
      },
      (err: unknown) => {
        if (live) setListed({ kind: "failed", code: errorCode(err) });
      },
    );
    return () => {
      live = false;
    };
  }, []);

  const create = (e: FormEvent) => {
    e.preventDefault();
    // One notice slot for the create: another try takes the old failure
    // down.
    clear("token-create");
    setBusy(true);
    setInvalid(undefined);
    setCreated(null);
    createApiToken(name, expiry).then(
      (answer) => {
        setListed((l) =>
          l.kind === "ready"
            ? { ...l, tokens: [answer.token, ...l.tokens] }
            : l,
        );
        setCreated({ name: answer.token.name, secret: answer.secret });
        setName("");
        setBusy(false);
      },
      (err: unknown) => {
        const field = err instanceof ApiError ? err.field : undefined;
        setInvalid(field);
        show("token-create", {
          title: t("actionFailed", { ns: "notify" }),
          body:
            field === "name"
              ? t("invalidTokenName")
              : field === "expiresInDays"
                ? t("invalidTokenExpiry")
                : t(errorCode(err), { ns: "errors" }),
          icon: "alert",
          error: true,
        });
        setBusy(false);
      },
    );
  };
  const removed = (id: string) =>
    setListed((l) =>
      l.kind === "ready"
        ? { ...l, tokens: l.tokens.filter((k) => k.id !== id) }
        : l,
    );

  return (
    <div className="tok">
      <form className="tok-form" onSubmit={create} aria-label={t("tokens")}>
        <div className="field tok-name">
          <label htmlFor="token-name">{t("tokenName")}</label>
          <input
            id="token-name"
            className="input"
            type="text"
            autoComplete="off"
            spellCheck={false}
            required
            maxLength={MAX_NAME}
            placeholder={t("tokenNamePlaceholder")}
            value={name}
            aria-invalid={invalid === "name" || undefined}
            onChange={(e) => {
              setName(e.target.value);
              if (invalid === "name") setInvalid(undefined);
            }}
          />
        </div>
        <div className="field">
          <label htmlFor="token-expires">{t("tokenExpires")}</label>
          <select
            id="token-expires"
            className="input select"
            value={expiry}
            aria-invalid={invalid === "expiresInDays" || undefined}
            onChange={(e) => setExpiry(Number(e.target.value) as Expiry)}
          >
            {EXPIRIES.map((d) => (
              <option key={d} value={d}>
                {t(expiryKeys[d])}
              </option>
            ))}
          </select>
        </div>
        <button
          type="submit"
          className="btn primary"
          disabled={busy || name.trim() === ""}
        >
          {busy ? t("tokenCreating") : t("tokenCreate")}
        </button>
      </form>
      {created && (
        <CreatedPanel created={created} onDone={() => setCreated(null)} />
      )}
      {listed.kind === "failed" && (
        <p className="page-error" role="alert">
          {t("tokensLoadFailed")} {t(listed.code, { ns: "errors" })}
        </p>
      )}
      {listed.kind === "ready" && (
        <div className="conn">
          {listed.tokens.length === 0 ? (
            <p className="conn-row tok-empty">{t("tokensEmpty")}</p>
          ) : (
            listed.tokens.map((k) => (
              <TokenRow
                key={k.id}
                token={k}
                now={listed.now}
                onRemoved={removed}
              />
            ))
          )}
        </div>
      )}
    </div>
  );
}

// CreatedPanel shows a new token's secret once, with a copy button and how to
// send it.
function CreatedPanel({
  created,
  onDone,
}: {
  created: Created;
  onDone: () => void;
}) {
  const { t } = useTranslation("settings");
  const [copied, setCopied] = useState<"ok" | "failed" | null>(null);
  const secretRef = useRef<HTMLOutputElement>(null);
  const clear = useRef<ReturnType<typeof setTimeout>>(undefined);
  useEffect(() => () => clearTimeout(clear.current), []);

  const copy = () => {
    void copyText(created.secret).then((ok) => {
      clearTimeout(clear.current);
      setCopied(ok ? "ok" : "failed");
      if (ok) {
        clear.current = setTimeout(() => setCopied(null), 2000);
      } else if (secretRef.current) {
        // Select the token: the owner copies it by hand.
        const range = document.createRange();
        range.selectNodeContents(secretRef.current);
        const sel = window.getSelection();
        sel?.removeAllRanges();
        sel?.addRange(range);
      }
    });
  };

  return (
    <div className="tok-created" role="region" aria-label={t("tokenSecret")}>
      <p className="form-status ok" role="status">
        {t("tokenCreated", { name: created.name })}
      </p>
      <div className="tok-secret-row">
        <output
          ref={secretRef}
          className="tok-secret"
          aria-label={t("tokenSecret")}
        >
          {created.secret}
        </output>
        <button type="button" className="btn sm" onClick={copy}>
          {/* Icon and label keyed apart: each stays a flex item of the
              button, its gap unchanged. */}
          <Icon
            key={copied === "ok" ? "icon-ok" : "icon-idle"}
            className={copied === "ok" ? "swap" : undefined}
            name={copied === "ok" ? "check" : "file"}
          />
          <span
            key={copied === "ok" ? "label-ok" : "label-idle"}
            className={copied === "ok" ? "swap" : undefined}
          >
            {copied === "ok" ? t("tokenCopied") : t("tokenCopy")}
          </span>
        </button>
      </div>
      {copied === "failed" && (
        <p className="form-status" role="alert">
          {t("tokenCopyFailed")}
        </p>
      )}
      <p className="tok-usage">
        {t("tokenUsage", { origin: window.location.origin })}
      </p>
      <div className="row-inline">
        <button type="button" className="btn sm" onClick={onDone}>
          {t("tokenDone")}
        </button>
      </div>
    </div>
  );
}

// TokenRow is one token: its name and prefix, when it was made, last used and
// expires, and its revoke, which asks first.
function TokenRow({
  token,
  now,
  onRemoved,
}: {
  token: ApiToken;
  now: number;
  onRemoved: (id: string) => void;
}) {
  const { t } = useTranslation("settings");
  const [confirming, setConfirming] = useState(false);
  const [busy, setBusy] = useState(false);

  const expires = token.expiresAt ? new Date(token.expiresAt) : undefined;
  const expired = expires !== undefined && expires.getTime() <= now;
  const meta = {
    created: formatDate(new Date(token.createdAt)),
    lastUsed: token.lastUsedAt
      ? formatDateTime(new Date(token.lastUsedAt))
      : t("tokenNever"),
    expires: expires ? formatDate(expires) : t("tokenNever"),
  };

  const revoke = () => {
    const slot = `token-revoke-${token.id}`;
    clear(slot);
    setBusy(true);
    deleteApiToken(token.id).then(
      () => onRemoved(token.id),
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
    <div className="conn-row" aria-label={token.name} role="group">
      <div className="conn-main">
        <span className="ic">
          <Icon name="key" />
        </span>
        <div className="grow">
          <div className="nm">
            {token.name}{" "}
            <span className="tok-prefix">
              {t("tokenPrefix", { prefix: token.prefix })}
            </span>
          </div>
          <div className="ds">
            {t(expired ? "tokenMetaExpired" : "tokenMeta", meta)}
          </div>
        </div>
        {expired && (
          <span className="label-pill pill-err">{t("tokenExpired")}</span>
        )}
        {!confirming && (
          <div className="acts">
            <button
              type="button"
              className="btn sm ghost"
              disabled={busy}
              onClick={() => setConfirming(true)}
            >
              {t("tokenRevoke")}
            </button>
          </div>
        )}
      </div>
      {confirming && (
        <div className="confirm" role="alertdialog" aria-label={token.name}>
          {t("confirmRevoke", { name: token.name })}
          <div className="row-inline">
            <button
              type="button"
              className="btn sm danger"
              disabled={busy}
              onClick={revoke}
            >
              {busy ? t("tokenRevoking") : t("tokenRevoke")}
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
    </div>
  );
}
