import { useCallback, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { checkEgress, errorCode, getEgress, setEgressMode } from "../api";
import type {
  EgressMode,
  EgressOverview,
  EgressState,
  ErrorCode,
} from "../api/types.gen";
import { formatDateTime, formatNumber } from "../i18n/format";
import { Icon } from "../shell";
import "./egress.css";

const statePill = {
  locked: "pill-ok",
  not_locked: "pill-sun",
  proxy_down: "pill-err",
  unknown: "pill-mute",
  off: "pill-mute",
} as const satisfies Record<EgressState, string>;

const stateText = {
  locked: "stateLocked",
  not_locked: "stateNotLocked",
  proxy_down: "stateProxyDown",
  unknown: "stateUnknown",
  off: "stateOff",
} as const satisfies Record<EgressState, string>;

const stateHint = {
  locked: "hintLocked",
  not_locked: "hintNotLocked",
  proxy_down: "hintProxyDown",
  unknown: "hintUnknown",
  off: "hintOff",
} as const satisfies Record<EgressState, string>;

const modes = [
  ["off", "modeOff", "modeOffHint"],
  ["ask", "modeAsk", "modeAskHint"],
  ["strict", "modeStrict", "modeStrictHint"],
] as const satisfies readonly (readonly [EgressMode, string, string])[];

// EgressStatus is the lock's state as a pill with its one-line explanation
// and when it was checked. With the switch on, Check now asks the sandbox at
// once; the overview it answers goes to onChecked.
export function EgressStatus({
  o,
  onChecked,
}: {
  o: EgressOverview;
  onChecked: (o: EgressOverview) => void;
}) {
  const { t } = useTranslation("egress");
  const [checking, setChecking] = useState(false);
  const [failed, setFailed] = useState<ErrorCode | null>(null);
  const check = () => {
    setChecking(true);
    setFailed(null);
    checkEgress().then(
      (v) => {
        setChecking(false);
        onChecked(v);
      },
      (err: unknown) => {
        setChecking(false);
        setFailed(errorCode(err));
      },
    );
  };
  return (
    <div className="eg-status">
      <span className="eg-status-line">
        <span className={`label-pill ${statePill[o.state]}`}>
          {t("lock")}&ensp;·&ensp;{t(stateText[o.state])}
        </span>
        {o.enabled && (
          <button
            type="button"
            className="btn sm"
            aria-busy={checking || undefined}
            disabled={checking}
            onClick={check}
          >
            <Icon name="reload" />
            {t(checking ? "checking" : "checkNow")}
          </button>
        )}
      </span>
      <p className="eg-hint">
        {t(stateHint[o.state], { reason: o.reason ?? t("none") })}
        {o.checkedAt &&
          ` ${t("checked", { time: formatDateTime(new Date(o.checkedAt)) })}`}
      </p>
      {failed && (
        <p className="page-error">
          {t("checkFailed", { reason: t(failed, { ns: "errors" }) })}
        </p>
      )}
    </div>
  );
}

// NetworkSection is Settings' short look at the sandbox's way out: the
// lock's state, today's counts, the mode for unknown hosts, Flow's own
// addresses (always refused) and the way to the host lists. waiting is the
// open questions' count as the app stream keeps it: a change reads the
// overview again. unseen is the unapproved hosts not seen yet: the dot by
// the way to the lists.
export function NetworkSection({
  waiting,
  unseen = 0,
  onManage,
}: {
  waiting: number;
  unseen?: number;
  onManage: () => void;
}) {
  const { t } = useTranslation("egress");
  const [o, setO] = useState<EgressOverview | null>(null);
  const [error, setError] = useState<ErrorCode | null>(null);
  const [modeError, setModeError] = useState(false);
  const [saving, setSaving] = useState(false);

  // Only the newest read's answer counts, and none begun before an overview
  // of our own (take): an older one never overwrites it.
  const generation = useRef(0);
  const load = useCallback(() => {
    const gen = ++generation.current;
    getEgress().then(
      (v) => {
        if (gen !== generation.current) return;
        setO(v);
        setError(null);
      },
      (err: unknown) => {
        if (gen === generation.current) setError(errorCode(err));
      },
    );
  }, []);
  const take = (v: EgressOverview) => {
    generation.current++;
    setO(v);
  };
  useEffect(() => {
    load();
  }, [load, waiting]);

  if (!o) {
    return error ? (
      <div className="eg-sec">
        <p className="page-error">{t("loadFailed")}</p>
        <button type="button" className="btn sm" onClick={load}>
          <Icon name="reload" />
          {t("retry")}
        </button>
      </div>
    ) : null;
  }

  const pick = (m: EgressMode) => {
    if (m === o.mode || saving) return;
    setSaving(true);
    setModeError(false);
    setEgressMode(m).then(
      (v) => {
        take(v);
        setSaving(false);
      },
      () => {
        setModeError(true);
        setSaving(false);
      },
    );
  };

  return (
    <div className="eg-sec">
      <EgressStatus o={o} onChecked={take} />
      <p className="eg-today">
        {t("today", {
          connections: formatNumber(o.today.connections),
          blocked: formatNumber(o.today.blocked),
          waiting: formatNumber(o.today.waiting),
        })}
      </p>
      <fieldset className="eg-modes" disabled={saving}>
        <legend>{t("unknownHosts")}</legend>
        {modes.map(([m, name, hint]) => (
          <label key={m} className="eg-mode">
            <input
              type="radio"
              name="egress-mode"
              value={m}
              checked={o.mode === m}
              onChange={() => pick(m)}
            />
            <span>
              <span className="eg-mode-name">{t(name)}</span>
              <span className="eg-mode-hint">{t(hint)}</span>
            </span>
          </label>
        ))}
        {modeError && <p className="page-error">{t("modeFailed")}</p>}
      </fieldset>
      {o.own.length > 0 && (
        <ul className="eg-own" aria-label={t("ownLabel")}>
          {o.own.map((a) => (
            <li key={`${a.name}-${a.address}`}>
              <code>{a.address}</code>
              <span>{t("ownFrom", { name: a.name })}</span>
            </li>
          ))}
        </ul>
      )}
      <button type="button" className="eg-manage" onClick={onManage}>
        <span className="eg-manage-main">
          <span className="eg-manage-name">{t("manage")}</span>
          {unseen > 0 && (
            <span className="eg-unseen">
              <span className="log-dot" aria-hidden="true" />
              {t("settingsAlertHosts", {
                ns: "shell",
                count: unseen,
                n: formatNumber(unseen),
              })}
            </span>
          )}
        </span>
        <span className="eg-manage-counts">
          {t("counts", {
            allowed: formatNumber(o.allowed),
            blocked: formatNumber(o.blocked),
            builtin: formatNumber(o.builtin.length),
          })}
        </span>
        <Icon name="chevRight" />
      </button>
    </div>
  );
}
