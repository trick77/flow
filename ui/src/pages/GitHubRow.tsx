import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { disconnectGitHub, errorCode, listGitHubInstallations } from "../api";
import type {
  GitHubConnection,
  GitHubInstallation,
  GitHubPermissionGap,
} from "../api/types.gen";
import { formatDate } from "../i18n/format";
import { clear, show } from "../notify";
import { Icon } from "../shell";
import { DeviceOutcome, DevicePanel, flowEnded } from "./DevicePanel";
import { rowState, type RowState } from "./github";
import { useDeviceFlow, type FlowState } from "./useDeviceFlow";

const pill: Record<
  RowState,
  {
    key:
      | "pillUnavailable"
      | "pillNotConnected"
      | "pillConnecting"
      | "pillConnected"
      | "pillReconnect"
      | "pillError";
    tone: string;
  }
> = {
  unavailable: { key: "pillUnavailable", tone: "pill-mute" },
  disconnected: { key: "pillNotConnected", tone: "pill-mute" },
  connecting: { key: "pillConnecting", tone: "pill-sun" },
  connected: { key: "pillConnected", tone: "pill-ok" },
  reconnect: { key: "pillReconnect", tone: "pill-sun" },
  error: { key: "pillError", tone: "pill-err" },
};

// shownState is the row's state: the server's, unless this page knows
// better (a code is out, or the server turned out to have no GitHub App). A
// connection stays connected while a reconnect code is out: the stored token
// works until the new one replaces it.
function shownState(conn: GitHubConnection, flow: FlowState): RowState {
  if (flow.phase === "unavailable") return "unavailable";
  const server = rowState(conn);
  if (
    (flow.phase === "waiting" || flow.phase === "starting") &&
    server !== "connected"
  ) {
    return "connecting";
  }
  return server;
}

// permissionKeys names GitHub's permissions as Settings shows them; another
// one shows as GitHub's name.
const permissionKeys: Record<
  string,
  | "githubPermActions"
  | "githubPermContents"
  | "githubPermMetadata"
  | "githubPermPullRequests"
  | "githubPermWorkflows"
> = {
  actions: "githubPermActions",
  contents: "githubPermContents",
  metadata: "githubPermMetadata",
  pull_requests: "githubPermPullRequests",
  workflows: "githubPermWorkflows",
};

// useInstallationGaps is the installations that are suspended or grant less
// than Flow needs, read while connected: on mount, when the connection is a
// new one (login, connectedAt: a reconnect; not the new object every
// connections.updated frame brings) and each time the tab becomes visible
// again, so a gap fixed on GitHub in another tab goes away on return. A newer
// read wins; a failed one keeps the last answer. A new connection, or none,
// starts from nothing: no gap of an earlier one shows while it is read.
function useInstallationGaps(
  connection: GitHubConnection,
): GitHubInstallation[] {
  const connected = rowState(connection) === "connected";
  const { login, connectedAt } = connection;
  const [gaps, setGaps] = useState<GitHubInstallation[]>([]);
  useEffect(() => {
    if (!connected) return;
    let latest = 0;
    let live = true;
    const load = () => {
      const n = ++latest;
      listGitHubInstallations().then(
        (a) => {
          if (!live || n !== latest) return;
          setGaps(
            (a.installations ?? []).filter(
              (i) => i.suspended || (i.missing ?? []).length > 0,
            ),
          );
        },
        () => {
          // A failed read says nothing new: the last answer stays.
        },
      );
    };
    const onVisibility = () => {
      if (document.visibilityState === "visible") load();
    };
    load();
    document.addEventListener("visibilitychange", onVisibility);
    return () => {
      live = false;
      document.removeEventListener("visibilitychange", onVisibility);
      // The next run (a new connection) or none (disconnected) starts empty.
      setGaps([]);
    };
  }, [connected, login, connectedAt]);
  return connected ? gaps : [];
}

// GitHubRow is the GitHub connection in Settings: its state, connecting with
// GitHub's device flow (a code the owner enters on GitHub, polled until
// confirmed) and disconnecting, which asks first. A connected row can connect
// again: the confirmed code replaces the stored token. onConnected gets the
// connection a confirmed code answered; onChanged asks for the connections
// again after a disconnect.
export function GitHubRow({
  connection,
  onConnected,
  onChanged,
}: {
  connection: GitHubConnection;
  onConnected: (c: GitHubConnection) => void;
  onChanged: () => void;
}) {
  const { t } = useTranslation("settings");
  const device = useDeviceFlow(onConnected, {
    reconnect: rowState(connection) === "connected",
  });
  const flow = device.state;
  const state = shownState(connection, flow);
  const [confirming, setConfirming] = useState(false);
  const [busy, setBusy] = useState(false);
  const gaps = useInstallationGaps(connection);
  const gapLine = (account: string, g: GitHubPermissionGap) => {
    const key = permissionKeys[g.permission];
    const level = (l: string) =>
      l === ""
        ? t("githubPermissionNone")
        : l === "read"
          ? t("githubLevelRead")
          : l === "write"
            ? t("githubLevelWrite")
            : l;
    return t("githubPermissionGap", {
      account,
      permission: key ? t(key) : g.permission,
      granted: level(g.granted),
      needed: level(g.needed),
    });
  };

  // One notice slot for the disconnect: another try takes the old failure
  // down.
  const remove = () => {
    clear("github-disconnect");
    setBusy(true);
    disconnectGitHub().then(
      () => {
        setConfirming(false);
        setBusy(false);
        device.reset();
        onChanged();
      },
      (err: unknown) => {
        show("github-disconnect", {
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
  // A new connect is another try: the old disconnect failure goes.
  const connect = () => {
    clear("github-disconnect");
    device.start();
  };

  const sep = t("githubSeparator");
  let description: string;
  switch (state) {
    case "unavailable":
      description = t("githubUnavailable");
      break;
    case "disconnected":
      description = t("githubDisconnectedHint");
      break;
    case "connecting":
      // With a code out here, the panel below says what to do.
      description =
        flow.phase === "waiting" || flow.phase === "starting"
          ? t("githubDisconnectedHint")
          : t("githubPendingHint");
      break;
    case "connected": {
      const parts = [
        connection.login
          ? t("githubConnectedAs", { login: connection.login })
          : t("githubConnected"),
      ];
      if (connection.connectedAt) {
        parts.push(
          t("githubSince", {
            date: formatDate(new Date(connection.connectedAt)),
          }),
        );
      }
      if (connection.refreshExpiresAt) {
        parts.push(
          t("githubRenewBy", {
            date: formatDate(new Date(connection.refreshExpiresAt)),
          }),
        );
      }
      description = t("githubConnectedLine", {
        status: parts.join(sep),
        hint: t("githubReconnectHint"),
      });
      break;
    }
    case "reconnect":
      description = t("githubExpiredHint");
      break;
    default:
      description = t("githubUnknownState");
  }

  const ended = flowEnded(flow);
  const waiting = flow.phase === "waiting" ? flow.flow : null;
  const starting = flow.phase === "starting";
  const showActs = !confirming && !waiting && state !== "unavailable";
  const p = pill[state];

  return (
    <div className="conn-row" aria-label={t("github")} role="group">
      <div className="conn-main">
        <span className="ic">
          <Icon name="repo" />
        </span>
        <div className="grow">
          <div className="nm">{t("github")}</div>
          <div className={state === "reconnect" ? "ds warn" : "ds"}>
            {description}
          </div>
        </div>
        <span className={`label-pill ${p.tone}`} role="status">
          {t(p.key)}
        </span>
        {showActs && (
          <div className="acts">
            {state === "connected" ? (
              <button
                type="button"
                className="btn sm"
                disabled={starting || busy}
                onClick={connect}
              >
                {starting ? t("starting") : t("reconnect")}
              </button>
            ) : (
              <button
                type="button"
                className={state === "reconnect" ? "btn sm primary" : "btn sm"}
                disabled={starting || busy}
                onClick={connect}
              >
                {starting
                  ? t("starting")
                  : ended
                    ? t("tryAgain")
                    : state === "connecting"
                      ? t("startAgain")
                      : state === "disconnected"
                        ? t("connect")
                        : t("reconnect")}
              </button>
            )}
            {(state === "connected" ||
              state === "reconnect" ||
              state === "error") && (
              <button
                type="button"
                className="btn sm ghost"
                disabled={busy || starting}
                onClick={() => setConfirming(true)}
              >
                {t("disconnect")}
              </button>
            )}
          </div>
        )}
      </div>
      {gaps.map((inst) => (
        <div key={inst.id} className="conn-note" role="status">
          {inst.suspended ? (
            <div className="ds warn">
              {t("githubInstallationSuspended", { account: inst.account })}
            </div>
          ) : (
            <>
              {inst.missing.map((g) => (
                <div key={g.permission} className="ds warn">
                  {gapLine(inst.account, g)}
                </div>
              ))}
              <div className="row-inline">
                <a
                  className="btn sm"
                  href={inst.appSettingsUrl}
                  target="_blank"
                  rel="noopener noreferrer"
                >
                  <Icon name="external" />
                  {t("githubFixApp")}
                </a>
                <span className="ds">{t("githubFixAppHint")}</span>
              </div>
            </>
          )}
          <div className="row-inline">
            <a
              className="btn sm"
              href={inst.installationUrl}
              target="_blank"
              rel="noopener noreferrer"
            >
              <Icon name="external" />
              {t("githubFixInstallation")}
            </a>
            <span className="ds">
              {inst.suspended
                ? t("githubFixSuspendedHint")
                : t("githubFixInstallationHint")}
            </span>
          </div>
        </div>
      ))}
      {waiting && (
        <DevicePanel
          flow={waiting}
          remainingMs={device.remainingMs}
          paused={device.paused}
          onCancel={device.cancel}
        />
      )}
      <DeviceOutcome flow={flow} />
      {confirming && (
        <div className="confirm" role="alertdialog" aria-label={t("github")}>
          {t("confirmDisconnect")}
          <div className="row-inline">
            <button
              type="button"
              className="btn sm danger"
              disabled={busy}
              onClick={remove}
            >
              {busy ? t("disconnecting") : t("disconnect")}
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
