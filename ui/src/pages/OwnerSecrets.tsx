import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import {
  deleteOwnerSecret,
  errorCode,
  listOwnerSecrets,
  putOwnerSecret,
} from "../api";
import type { ErrorCode, OwnerSecret } from "../api/types.gen";
import { formatDate, formatDateTime } from "../i18n/format";
import { clear, show } from "../notify";
import { Icon } from "../shell";
import { SettingRow } from "./SettingRow";

// NAME is the backend's layout.ValidName: the secret's file name in the
// sandbox.
const NAME = /^[a-z0-9][a-z0-9._-]{0,62}$/;
const MAX_NAME = 63;

type Listed =
  | { kind: "loading" }
  | { kind: "failed"; code: ErrorCode }
  | { kind: "ready"; secrets: OwnerSecret[] };

// Draft is a secret to store: its name and value.
type Draft = { name: string; value: string };
const BLANK: Draft = { name: "", value: "" };

// blank reports a value the server would refuse as empty: nothing but the
// white space it trims (Unicode White_Space and U+FEFF; \s lacks U+0085).
const blank = (value: string) => /^[\s\u0085]*$/.test(value);

// OwnerSecrets is the owner's stored secrets: a row that opens the form to
// store one (a name in use replaces it), and the list by name with a delete
// on each, which asks first. A value is never shown again.
export function OwnerSecrets() {
  const { t } = useTranslation("settings");
  const [listed, setListed] = useState<Listed>({ kind: "loading" });

  useEffect(() => {
    let live = true;
    listOwnerSecrets().then(
      (secrets) => {
        if (live) setListed({ kind: "ready", secrets });
      },
      (err: unknown) => {
        if (live) setListed({ kind: "failed", code: errorCode(err) });
      },
    );
    return () => {
      live = false;
    };
  }, []);

  const store = (d: Draft) =>
    putOwnerSecret(d.name, d.value).then((stored) => {
      setListed((l) =>
        l.kind === "ready"
          ? {
              ...l,
              // By code unit, as the server lists them (SQLite's byte
              // order); localeCompare would put '_' elsewhere.
              secrets: [
                ...l.secrets.filter((s) => s.name !== stored.name),
                stored,
              ].sort((a, b) =>
                a.name < b.name ? -1 : a.name > b.name ? 1 : 0,
              ),
            }
          : l,
      );
    });
  const removed = (name: string) =>
    setListed((l) =>
      l.kind === "ready"
        ? { ...l, secrets: l.secrets.filter((s) => s.name !== name) }
        : l,
    );

  return (
    <div className="tok">
      {listed.kind === "failed" && (
        <p className="page-error" role="alert">
          {t("secretsLoadFailed")} {t(listed.code, { ns: "errors" })}
        </p>
      )}
      <div className="conn">
        <SettingRow
          label={t("secretNew")}
          value={t("secretNewValue")}
          tone="muted"
          hint={t("secretNewHint")}
          saved={BLANK}
          dirty={(d) => d.name !== "" && !blank(d.value)}
          blocked={(d) => !NAME.test(d.name)}
          save={store}
          slot="secret-store"
          fieldError={(f) =>
            f.field === "name"
              ? t("invalidSecretName")
              : f.field === "value"
                ? t("invalidSecretValue")
                : f.field === "secrets"
                  ? t("invalidSecretCount")
                  : undefined
          }
          saveLabel={t("secretStore")}
          busyLabel={t("secretStoring")}
        >
          {({ draft, set, invalid, inputId, hintId }) => (
            <div className="tok-form secrets-form">
              <div className="field tok-name">
                <label htmlFor={inputId}>{t("secretName")}</label>
                <input
                  id={inputId}
                  className="input mono"
                  type="text"
                  autoComplete="off"
                  spellCheck={false}
                  autoFocus
                  required
                  maxLength={MAX_NAME}
                  placeholder={t("secretNamePlaceholder")}
                  value={draft.name}
                  aria-describedby={hintId}
                  aria-invalid={
                    invalid === "name" ||
                    (draft.name !== "" && !NAME.test(draft.name)) ||
                    undefined
                  }
                  onChange={(e) => set({ ...draft, name: e.target.value })}
                />
              </div>
              <ValueField
                id={`${inputId}-value`}
                value={draft.value}
                invalid={invalid === "value"}
                onChange={(value) => set({ ...draft, value })}
              />
            </div>
          )}
        </SettingRow>
        {listed.kind === "ready" &&
          (listed.secrets.length === 0 ? (
            <p className="conn-row tok-empty">{t("secretsEmpty")}</p>
          ) : (
            listed.secrets.map((s) => (
              <SecretItem key={s.name} secret={s} onRemoved={removed} />
            ))
          ))}
      </div>
    </div>
  );
}

// ValueField is the value's field, masked until Show. Its state lives with
// the open form: closing it masks the field again.
function ValueField({
  id,
  value,
  invalid,
  onChange,
}: {
  id: string;
  value: string;
  invalid: boolean;
  onChange: (value: string) => void;
}) {
  const { t } = useTranslation("settings");
  const [shown, setShown] = useState(false);
  return (
    <div className="field">
      <label htmlFor={id}>{t("secretValueLabel")}</label>
      <div className="secret-field">
        <textarea
          id={id}
          className={shown ? "secret-input" : "secret-input masked"}
          name="flow-owner-secret"
          rows={2}
          value={value}
          autoComplete="off"
          autoCapitalize="off"
          autoCorrect="off"
          spellCheck={false}
          data-1p-ignore="true"
          data-lpignore="true"
          data-bwignore="true"
          data-form-type="other"
          aria-invalid={invalid || undefined}
          onChange={(e) => onChange(e.target.value)}
        />
        <button
          className="btn ghost secret-toggle"
          type="button"
          aria-controls={id}
          aria-pressed={shown}
          onClick={() => setShown((s) => !s)}
        >
          {shown ? t("secretHide") : t("secretShow")}
        </button>
      </div>
    </div>
  );
}

// SecretItem is one stored secret: its name, its file in the sandbox, when it
// was stored and last replaced, and its delete, which asks first.
function SecretItem({
  secret,
  onRemoved,
}: {
  secret: OwnerSecret;
  onRemoved: (name: string) => void;
}) {
  const { t } = useTranslation("settings");
  const [confirming, setConfirming] = useState(false);
  const [busy, setBusy] = useState(false);

  const remove = () => {
    const slot = `secret-delete-${secret.name}`;
    clear(slot);
    setBusy(true);
    deleteOwnerSecret(secret.name).then(
      () => onRemoved(secret.name),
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
    <div className="conn-row" aria-label={secret.name} role="group">
      <div className="conn-main">
        <span className="ic">
          <Icon name="key" />
        </span>
        <div className="grow">
          <div className="nm">
            {secret.name}{" "}
            <span className="tok-prefix">
              {t("secretPath", { name: secret.name })}
            </span>
          </div>
          <div className="ds">
            {t("secretMeta", {
              created: formatDate(new Date(secret.createdAt)),
              updated: formatDateTime(new Date(secret.updatedAt)),
            })}
          </div>
        </div>
        {!confirming && (
          <div className="acts">
            <button
              type="button"
              className="btn sm ghost"
              disabled={busy}
              onClick={() => setConfirming(true)}
            >
              {t("secretDelete")}
            </button>
          </div>
        )}
      </div>
      {confirming && (
        <div className="confirm" role="alertdialog" aria-label={secret.name}>
          {t("confirmSecretDelete", { name: secret.name })}
          <div className="row-inline">
            <button
              type="button"
              className="btn sm danger"
              disabled={busy}
              onClick={remove}
            >
              {busy ? t("secretDeleting") : t("secretDelete")}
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
