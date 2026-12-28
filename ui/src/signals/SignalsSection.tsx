import { useCallback, useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import {
  createSignalToken,
  errorCode,
  getSignalSettings,
  listMcpServers,
  updateSignalSettings,
} from "../api";
import type {
  ErrorCode,
  McpServer,
  SignalSettings,
  SignalSettingsUpdate,
  SignalToken,
} from "../api/types.gen";
import { formatDateTime, formatTime } from "../i18n/format";
import { Icon } from "../shell/Icon";
import { Toggle } from "../schedules/parts";
import { copyText } from "../pages/clipboard";
import "./signals.css";

type Listed =
  | { kind: "loading" }
  | { kind: "failed"; code: ErrorCode }
  | { kind: "ready"; settings: SignalSettings };

const sameDay = (a: Date, b: Date) =>
  a.getFullYear() === b.getFullYear() &&
  a.getMonth() === b.getMonth() &&
  a.getDate() === b.getDate();

// SignalsSection is Settings' Signals section: the inbound's switch, where
// Radar posts its findings and with which token, what its sessions run with
// and, per project, whether they release and deploy. Each change saves on
// its own; onServerChosen gets the MCP server's id ("" for none) once a
// choice of it is saved.
export function SignalsSection({
  onServerChosen,
}: {
  onServerChosen?: (serverId: string) => void;
}) {
  const { t } = useTranslation("signals");
  const [listed, setListed] = useState<Listed>({ kind: "loading" });
  const [servers, setServers] = useState<McpServer[]>([]);
  const [serversError, setServersError] = useState(false);
  const [saveError, setSaveError] = useState<ErrorCode | null>(null);
  // The token just made: shown once, kept nowhere else.
  const [made, setMade] = useState<SignalToken | null>(null);

  const load = useCallback(() => {
    getSignalSettings().then(
      (settings) => setListed({ kind: "ready", settings }),
      (err: unknown) => setListed({ kind: "failed", code: errorCode(err) }),
    );
  }, []);
  useEffect(() => {
    load();
    listMcpServers().then(
      (answer) => setServers(answer.servers),
      () => setServersError(true),
    );
    // The settings are read once; each change answers with the new state.
  }, [load]);

  // put saves one change and takes its answer as the new state.
  const put = (body: SignalSettingsUpdate) => {
    setSaveError(null);
    updateSignalSettings(body).then(
      (settings) => {
        setListed({ kind: "ready", settings });
        if (body.mcpServerId !== undefined)
          onServerChosen?.(settings.mcpServerId ?? "");
      },
      (err: unknown) => setSaveError(errorCode(err)),
    );
  };

  const endpoint = `${window.location.origin}/api/signals/radar`;
  // The last push's time: "Today, 14:05" while it is today.
  const lastAt =
    listed.kind === "ready" && listed.settings.lastDeliveryAt !== undefined
      ? new Date(listed.settings.lastDeliveryAt)
      : undefined;
  // eslint-disable-next-line react-hooks/purity -- each render asks which day it is, a kept one would be stale after midnight
  const today = new Date();
  return (
    <div className="sig-set">
      {listed.kind === "failed" && (
        <p className="page-error" role="alert">
          {t("settingsLoadFailed")} {t(listed.code, { ns: "errors" })}{" "}
          <button type="button" className="btn sm" onClick={load}>
            {t("retry")}
          </button>
        </p>
      )}
      {saveError && (
        <p className="page-error" role="alert">
          {t("settingsSaveFailed")} {t(saveError, { ns: "errors" })}
        </p>
      )}
      {listed.kind === "ready" && (
        <>
          <div className="field">
            <div className="tog-row">
              <div>
                <div className="t">{t("enabled")}</div>
                <div className="d">{t("enabledHint")}</div>
              </div>
              <Toggle
                on={listed.settings.enabled}
                label={t("enabled")}
                onChange={(on) => put({ enabled: on })}
              />
            </div>
          </div>
          <div className="field">
            <span className="label">{t("lastDelivery")}</span>
            <div className="sig-last">
              {lastAt === undefined ? (
                <span className="sig-dim">{t("lastDeliveryNone")}</span>
              ) : sameDay(lastAt, today) ? (
                t("todayAt", { time: formatTime(lastAt) })
              ) : (
                formatDateTime(lastAt)
              )}
            </div>
          </div>
          <div className="field">
            <span className="label">{t("endpoint")}</span>
            <CopyRow
              label={t("endpoint")}
              value={endpoint}
              copyLabel={t("copyEndpoint")}
            />
            <span className="hint">{t("endpointHint")}</span>
          </div>
          <div className="field">
            <span className="label">{t("token")}</span>
            {made ? (
              <div className="once">
                {t("tokenOnce")}
                <CopyRow
                  label={t("token")}
                  value={made.token}
                  copyLabel={t("copyToken")}
                />
              </div>
            ) : (
              <div className="row-inline sig-token">
                <span className="sig-token-state">
                  {listed.settings.hasToken
                    ? t("tokenSet", { prefix: listed.settings.tokenPrefix })
                    : t("tokenNone")}
                </span>
                <button
                  type="button"
                  className="btn sm"
                  onClick={() => {
                    setSaveError(null);
                    createSignalToken().then(
                      (answer) => {
                        setMade(answer);
                        setListed((l) =>
                          l.kind === "ready"
                            ? {
                                kind: "ready",
                                settings: {
                                  ...l.settings,
                                  hasToken: true,
                                  tokenPrefix: answer.tokenPrefix,
                                },
                              }
                            : l,
                        );
                      },
                      (err: unknown) => setSaveError(errorCode(err)),
                    );
                  }}
                >
                  {listed.settings.hasToken
                    ? t("tokenRegenerate")
                    : t("tokenGenerate")}
                </button>
              </div>
            )}
            <span className="hint">{t("tokenHint")}</span>
          </div>
          <div className="field">
            <span className="label">{t("model")}</span>
            <div className="sig-ro">
              <Icon name="lock" />
              {listed.settings.model || t("modelNone")}
              <span className="note">{t("modelNote")}</span>
            </div>
          </div>
          <div className="field">
            <span className="label">{t("mcp")}</span>
            <div className="sig-picker" role="radiogroup" aria-label={t("mcp")}>
              <button
                type="button"
                role="radio"
                aria-checked={
                  listed.settings.mcpServerId === undefined ||
                  listed.settings.mcpServerId === ""
                }
                className="sig-opt"
                onClick={() => put({ mcpServerId: "" })}
              >
                <span className="box" aria-hidden="true">
                  <Icon name="check" />
                </span>
                <span className="nm">{t("mcpNone")}</span>
              </button>
              {servers.map((sv) => (
                <button
                  key={sv.id}
                  type="button"
                  role="radio"
                  aria-checked={listed.settings.mcpServerId === sv.id}
                  className="sig-opt"
                  onClick={() => put({ mcpServerId: sv.id })}
                >
                  <span className="box" aria-hidden="true">
                    <Icon name="check" />
                  </span>
                  <span className="nm mono">{sv.name}</span>
                  <span className="d">{sv.url}</span>
                </button>
              ))}
            </div>
            <span className="hint">
              {serversError ? t("mcpFailed") : t("mcpHint")}
            </span>
          </div>
          <div className="field">
            <span className="label">{t("ship")}</span>
            {listed.settings.projects.map((p) => (
              <div className="tog-row" key={p.projectId}>
                <div>
                  <div className="t">{p.projectName}</div>
                </div>
                <Toggle
                  on={p.ship}
                  label={t("shipToggle", { name: p.projectName })}
                  onChange={(on) =>
                    put({ projects: [{ projectId: p.projectId, ship: on }] })
                  }
                />
              </div>
            ))}
            <span className="hint">{t("shipHint")}</span>
          </div>
        </>
      )}
    </div>
  );
}

// CopyRow is a read-only value with its copy button; a copy that failed says
// so, so the owner can copy it by hand.
function CopyRow({
  label,
  value,
  copyLabel,
}: {
  label: string;
  value: string;
  copyLabel: string;
}) {
  const { t } = useTranslation("signals");
  const [state, setState] = useState<"ok" | "failed" | null>(null);
  const clear = useRef<ReturnType<typeof setTimeout>>(undefined);
  useEffect(() => () => clearTimeout(clear.current), []);
  const copy = () => {
    void copyText(value).then((ok) => {
      clearTimeout(clear.current);
      setState(ok ? "ok" : "failed");
      if (ok) clear.current = setTimeout(() => setState(null), 2000);
    });
  };
  return (
    <>
      <div className="row-inline">
        <input
          className="input mono"
          readOnly
          value={value}
          aria-label={label}
          onFocus={(e) => e.target.select()}
        />
        <button type="button" className="btn" title={copyLabel} onClick={copy}>
          <Icon name={state === "ok" ? "check" : "copy"} />
          {state === "ok" ? t("copied") : copyLabel}
        </button>
      </div>
      {state === "failed" && (
        <p className="page-error" role="alert">
          {t("copyFailed")}
        </p>
      )}
    </>
  );
}
