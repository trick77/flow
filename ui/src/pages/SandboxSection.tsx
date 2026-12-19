import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import {
  errorCode,
  getSetupLog,
  sandboxAction,
  sandboxBusy,
  sandboxDot,
  sandboxStale,
  sandboxStartable,
  updateProfile,
  type SandboxAction,
} from "../api";
import type { Profile, Sandbox, SandboxState } from "../api/types.gen";
import { formatDateTime } from "../i18n/format";
import { clear, show } from "../notify";
import { Icon } from "../shell";
import { useSandboxStep } from "../shell/sandboxStep";
import { SettingLine } from "./SettingRow";
import { SetupLog } from "./SetupLog";

const stateKeys = {
  none: "sandboxNone",
  setup: "sandboxSetup",
  warm: "sandboxWarm",
  stopping: "sandboxStopping",
  stopped: "sandboxStopped",
  failed: "sandboxFailed",
} as const satisfies Record<SandboxState, string>;

type LabelKey =
  | (typeof stateKeys)[SandboxState]
  | "sandboxBusySetup"
  | "sandboxBusyStopping"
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

// While a setup runs, whether its log has lines yet is asked this often (ms).
const POLL = 2000;

// useSetupLogHasLines says whether the setup log has lines: a setup without
// .flow/setup.sh writes none, its empty log is not worth offering. While live
// (a setup runs) it asks every POLL the page is visible, also after lines
// came: a new run's empty log takes the offer back. Enabled but not live (a
// setup left behind runs nothing) it asks once. The answer belongs to the run
// whose lines were seen; another run without lines, or enabled turning
// either way, forgets it. A failed read counts as no lines; an answer naming
// no run (flowd does not answer) changes nothing.
function useSetupLogHasLines(enabled: boolean, live: boolean): boolean {
  const [run, setRun] = useState<string | null>(null);
  const [wasEnabled, setWasEnabled] = useState(enabled);
  if (enabled !== wasEnabled) {
    setWasEnabled(enabled);
    setRun(null);
  }
  useEffect(() => {
    if (!enabled) return;
    let alive = true;
    let asking = false;
    const ask = () => {
      if (asking) return;
      asking = true;
      getSetupLog(0, 1)
        .then(
          (got) => {
            if (!alive) return;
            if (got.lines.length > 0) setRun(got.run);
            else if (got.run !== "") {
              setRun((r) => (r === got.run ? r : null));
            }
          },
          () => {},
        )
        .finally(() => {
          asking = false;
        });
    };
    ask();
    if (!live) {
      return () => {
        alive = false;
      };
    }
    const tick = () => {
      if (!document.hidden) ask();
    };
    const timer = setInterval(tick, POLL);
    document.addEventListener("visibilitychange", tick);
    return () => {
      alive = false;
      clearInterval(timer);
      document.removeEventListener("visibilitychange", tick);
    };
  }, [enabled, live]);
  return enabled && run !== null;
}

const pillTone = {
  warm: "pill-ok",
  busy: "pill-sun",
  failed: "pill-err",
  down: "pill-mute",
} as const;

// SandboxSection is the one sandbox every project runs in: its state, when it
// was last used, its flowd, why it failed, the auto-update switch (saved on
// the profile) and Start, Stop
// and Rebuild (which asks first). The state comes from the app stream alone:
// an action's answer may be older than an event the stream has shown.
export function SandboxSection({
  sandbox: sb,
  profile,
}: {
  sandbox?: Sandbox;
  profile?: Profile;
}) {
  const { t } = useTranslation("settings");
  const [sending, setSending] = useState(false);
  const [confirm, setConfirm] = useState(false);
  const [showLog, setShowLog] = useState(false);
  // While an operation runs, start, stop and rebuild would wait or be
  // refused with sandbox_busy: none is offered. A confirmation open when the
  // sandbox turns busy is dropped (the owner asked about a sandbox that has
  // changed since).
  const busy = sandboxBusy(sb);
  const stepText = useSandboxStep()(sb);
  const [wasBusy, setWasBusy] = useState(busy);
  if (busy !== wasBusy) {
    setWasBusy(busy);
    if (busy) setConfirm(false);
  }
  const setupFailed =
    sb?.state === "failed" && sb.errorCode === "sandbox_setup_failed";
  // While a setup runs its log is offered as it grows, once it has lines.
  const settingUp = sb?.state === "setup";
  const setupLogHasLines = useSetupLogHasLines(settingUp, settingUp && busy);
  // A setup that starts (a rebuild after a failed setup among them) opens
  // with its log closed: it opens on the owner's ask alone.
  const [wasSettingUp, setWasSettingUp] = useState(settingUp);
  if (settingUp !== wasSettingUp) {
    setWasSettingUp(settingUp);
    if (settingUp) setShowLog(false);
  }
  if (showLog && !setupFailed && !settingUp) setShowLog(false);

  // The auto-update switch holds the profile's value and saves each change
  // at once (updateProfile); a refused save puts it back and says why in a
  // slot of its own. It shows whatever the sandbox's state is, disabled
  // until the profile is known. A changed profile value moves the switch
  // (a change made on another device); the reads around a save hand new
  // objects holding the same value and leave it where the owner put it.
  const autoOf = profile?.sandboxAutoUpdate;
  const [auto, setAuto] = useState<boolean | undefined>(autoOf);
  const [sawAuto, setSawAuto] = useState(autoOf);
  if (autoOf !== sawAuto) {
    setSawAuto(autoOf);
    setAuto(autoOf);
  }
  // One save at a time: two answers out of order would leave the switch on
  // the older one.
  const savingAuto = useRef(false);
  const [autoBusy, setAutoBusy] = useState(false);
  const toggleAuto = (value: boolean) => {
    if (savingAuto.current) return;
    const slot = "sandbox-auto-update";
    clear(slot);
    savingAuto.current = true;
    setAutoBusy(true);
    setAuto(value);
    const done = () => {
      savingAuto.current = false;
      setAutoBusy(false);
    };
    updateProfile({ sandboxAutoUpdate: value }).then(
      (p) => {
        done();
        setAuto(p.sandboxAutoUpdate);
      },
      (err: unknown) => {
        done();
        setAuto(!value);
        show(slot, {
          title: t("actionFailed", { ns: "notify" }),
          body: t(errorCode(err), { ns: "errors" }),
          icon: "alert",
          error: true,
        });
      },
    );
  };
  const autoLine = (
    <SettingLine
      label={t("sandboxAutoUpdate")}
      note={t("sandboxAutoUpdateHint")}
      control={
        <label className="check">
          <input
            type="checkbox"
            checked={auto ?? false}
            disabled={profile === undefined || autoBusy}
            onChange={(e) => toggleAuto(e.target.checked)}
          />
          <span className="box" aria-hidden="true">
            <Icon name="check" />
          </span>
          <span className="sr">{t("sandboxAutoUpdate")}</span>
        </label>
      }
    />
  );

  if (!sb) {
    return (
      <div className="conn">
        <p className="conn-row tok-empty" role="status">
          {t("sandboxUnknown")}
        </p>
        {autoLine}
      </div>
    );
  }

  // The sandbox's actions share one notice slot: another try takes the old
  // failure down.
  const act = (action: SandboxAction) => {
    clear("sandbox-action");
    setSending(true);
    setConfirm(false);
    sandboxAction(action).then(
      () => setSending(false),
      (err: unknown) => {
        show("sandbox-action", {
          title: t("actionFailed", { ns: "notify" }),
          body: t(errorCode(err), { ns: "errors" }),
          icon: "alert",
          error: true,
        });
        setSending(false);
      },
    );
  };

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
          {sb.outdated && (
            <span
              className="label-pill pill-sun"
              role="status"
              title={t("sandboxOutdatedHint")}
            >
              {t("sandboxUpdate")}
            </span>
          )}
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
              <button
                type="button"
                className="btn sm ghost"
                disabled={sending}
                onClick={() => setConfirm(true)}
              >
                <Icon name="reload" />
                {t("sandboxRebuild")}
              </button>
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
        {settingUp && setupLogHasLines && (
          <div className="conn-note">
            {logToggle}
            {/* A setup left behind runs nothing: its log is not followed. */}
            {showLog && <SetupLog live={settingUp && busy} />}
          </div>
        )}
        {sb.state === "stopped" && !busy && (
          <p className="conn-note ds">{t("sandboxStoppedNote")}</p>
        )}
        {busy && stepText && <p className="conn-note ds">{stepText}</p>}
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
      </div>
      {autoLine}
    </div>
  );
}
