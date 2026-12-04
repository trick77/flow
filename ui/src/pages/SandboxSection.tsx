import { useState } from "react";
import { useTranslation } from "react-i18next";

import {
  errorCode,
  sandboxAction,
  sandboxBusy,
  sandboxDot,
  sandboxStale,
  sandboxStartable,
  type SandboxAction,
} from "../api";
import type { ErrorCode, Sandbox, SandboxState } from "../api/types.gen";
import { formatDateTime, formatNumber } from "../i18n/format";
import { Icon } from "../shell";
import { SetupLog } from "./SetupLog";

const stateKeys = {
  none: "sandboxNone",
  setup: "sandboxSetup",
  warm: "sandboxWarm",
  stopping: "sandboxStopping",
  stopped: "sandboxStopped",
  failed: "sandboxFailed",
  deleting: "sandboxDeleting",
} as const satisfies Record<SandboxState, string>;

type LabelKey =
  | (typeof stateKeys)[SandboxState]
  | "sandboxBusySetup"
  | "sandboxBusyStopping"
  | "sandboxBusyDeleting"
  | "sandboxBusyWorking"
  | "sandboxStaleSetup"
  | "sandboxStaleStop";

// stateLabel names the sandbox's state: what runs now while the server is
// busy with it; a setup or stop left behind in words of its own.
function stateLabel(sb: Sandbox): LabelKey {
  if (sandboxBusy(sb)) {
    switch (sb.state) {
      case "stopping":
        return "sandboxBusyStopping";
      case "deleting":
        return "sandboxBusyDeleting";
      case "warm":
        return "sandboxBusyWorking";
      default:
        return "sandboxBusySetup";
    }
  }
  if (sandboxStale(sb)) {
    return sb.state === "setup" ? "sandboxStaleSetup" : "sandboxStaleStop";
  }
  return stateKeys[sb.state];
}

const pillTone = {
  warm: "pill-ok",
  busy: "pill-sun",
  failed: "pill-err",
  down: "pill-mute",
} as const;

const GiB = 1024 ** 3;
const MiB = 1024 ** 2;

// SandboxSection is the one sandbox every project runs in: its state, when it
// was last used, its flowd, memory and disk, why it failed, and Start, Stop
// and Rebuild (which asks first). The state comes from the app stream alone:
// an action's answer may be older than an event the stream has shown.
export function SandboxSection({ sandbox: sb }: { sandbox?: Sandbox }) {
  const { t } = useTranslation("settings");
  const [sending, setSending] = useState(false);
  const [confirm, setConfirm] = useState(false);
  const [failed, setFailed] = useState<ErrorCode | null>(null);
  const [showLog, setShowLog] = useState(false);
  // While an operation runs, start, stop and rebuild would wait or be
  // refused with sandbox_busy: none is offered. A confirmation open when the
  // sandbox turns busy is dropped (the owner asked about a sandbox that has
  // changed since).
  const busy = sandboxBusy(sb);
  const [wasBusy, setWasBusy] = useState(busy);
  if (busy !== wasBusy) {
    setWasBusy(busy);
    if (busy) setConfirm(false);
  }
  const setupFailed =
    sb?.state === "failed" && sb.errorCode === "sandbox_setup_failed";
  // While a setup runs its log is offered as it grows.
  const settingUp = sb?.state === "setup";
  if (showLog && !setupFailed && !settingUp) setShowLog(false);

  if (!sb) {
    return (
      <div className="conn">
        <p className="conn-row tok-empty" role="status">
          {t("sandboxUnknown")}
        </p>
      </div>
    );
  }

  const act = (action: SandboxAction) => {
    setSending(true);
    setFailed(null);
    setConfirm(false);
    sandboxAction(action).then(
      () => setSending(false),
      (err: unknown) => {
        setFailed(errorCode(err));
        setSending(false);
      },
    );
  };

  const size = (bytes: number) =>
    bytes >= GiB
      ? t("sandboxGiB", {
          n: formatNumber(bytes / GiB, { maximumFractionDigits: 1 }),
        })
      : t("sandboxMiB", { n: formatNumber(Math.round(bytes / MiB)) });
  const facts = [
    sb.lastUsedAt
      ? t("sandboxLastUsed", {
          time: formatDateTime(new Date(sb.lastUsedAt)),
        })
      : t("sandboxNeverUsed"),
  ];
  if (sb.flowdVersion) {
    facts.push(t("sandboxFlowd", { version: sb.flowdVersion }));
  }
  if (sb.memoryBytes !== undefined) {
    facts.push(t("sandboxMemory", { size: size(sb.memoryBytes) }));
  }
  if (sb.diskBytes !== undefined) {
    facts.push(t("sandboxDisk", { size: size(sb.diskBytes) }));
  }
  const startable = sandboxStartable(sb);
  const label = t(stateLabel(sb));
  const logToggle = (
    <div className="row-inline">
      <button
        type="button"
        className="btn sm ghost"
        aria-expanded={showLog}
        onClick={() => setShowLog((s) => !s)}
      >
        <Icon name="list" />
        {showLog
          ? t("hideSetupLog", { ns: "projects" })
          : t("setupLog", { ns: "projects" })}
      </button>
    </div>
  );

  return (
    <div className="conn">
      <div className="conn-row" role="group" aria-label={t("sandbox")}>
        <div className="conn-main">
          <span className="ic">
            <Icon name="box" />
          </span>
          <div className="grow">
            <div className="nm">{t("sandbox")}</div>
            <div className="ds">
              {facts.map((f, i) => (
                <span key={i}>
                  {i > 0 && <>&ensp;·&ensp;</>}
                  {f}
                </span>
              ))}
            </div>
          </div>
          <span
            className={`label-pill ${pillTone[sandboxDot(sb)]}`}
            role="status"
          >
            {label}
          </span>
          {!confirm && !busy && (
            <div className="acts">
              {startable && (
                <button
                  type="button"
                  className="btn sm"
                  disabled={sending}
                  onClick={() => act("start")}
                >
                  {t("sandboxStart")}
                </button>
              )}
              {sb.state === "warm" && (
                <button
                  type="button"
                  className="btn sm"
                  disabled={sending}
                  onClick={() => act("stop")}
                >
                  {t("sandboxStop")}
                </button>
              )}
              {sb.state !== "deleting" && (
                <button
                  type="button"
                  className="btn sm ghost"
                  disabled={sending}
                  onClick={() => setConfirm(true)}
                >
                  <Icon name="reload" />
                  {t("sandboxRebuild")}
                </button>
              )}
            </div>
          )}
        </div>
        {sb.state === "failed" && sb.errorCode && (
          <div className="conn-note">
            <p className="ds warn">
              {setupFailed
                ? t("sandboxSetupFailed")
                : t(sb.errorCode, { ns: "errors" })}
            </p>
            {setupFailed && logToggle}
            {showLog && <SetupLog />}
          </div>
        )}
        {settingUp && (
          <div className="conn-note">
            {logToggle}
            {/* A setup left behind runs nothing: its log is not followed. */}
            {showLog && <SetupLog live={settingUp && busy} />}
          </div>
        )}
        {sb.outdated && (
          <p className="conn-note ds">{t("sandboxOutdatedHint")}</p>
        )}
        {busy && <p className="conn-note ds">{t("sandboxBusyNote")}</p>}
        {confirm && !busy && (
          <div className="confirm" role="alertdialog" aria-label={t("sandbox")}>
            {t("confirmRebuild")}
            <div className="row-inline">
              <button
                type="button"
                className="btn sm danger"
                onClick={() => act("rebuild")}
              >
                {t("confirmRebuildAction")}
              </button>
              <button
                type="button"
                className="btn sm ghost"
                onClick={() => setConfirm(false)}
              >
                {t("cancel")}
              </button>
            </div>
          </div>
        )}
        {failed && (
          <p className="page-error" role="alert">
            {t(failed, { ns: "errors" })}
          </p>
        )}
      </div>
    </div>
  );
}
