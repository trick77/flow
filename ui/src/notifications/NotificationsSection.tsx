import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { errorCode, getPushConfig, sendTestPush, updateProfile } from "../api";
import type { ErrorCode, Profile, PushConfig } from "../api/types.gen";
import { formatNumber } from "../i18n/format";
import { clear, notify, show } from "../notify";
import { DisclosureRow, SettingLine } from "../pages/SettingRow";
import { Icon } from "../shell/Icon";
import {
  currentEndpoint,
  disablePush,
  enablePush,
  pushSupport,
  PushPermissionError,
} from "./pushDevice";

type Kind =
  "notifyNeedsYou" | "notifyTurnDone" | "notifyTurnFailed" | "notifySystem";
type Kinds = Record<Kind, boolean>;

// KINDS are the four switches with their texts, in the order shown.
const KINDS: { field: Kind; label: KindText; hint?: KindText }[] = [
  { field: "notifyNeedsYou", label: "needsYou", hint: "needsYouHint" },
  { field: "notifyTurnDone", label: "turnDone" },
  { field: "notifyTurnFailed", label: "turnFailed" },
  { field: "notifySystem", label: "system", hint: "systemHint" },
];
type KindText =
  | "needsYou"
  | "needsYouHint"
  | "turnDone"
  | "turnFailed"
  | "system"
  | "systemHint";

function kindsOf(p: Profile): Kinds {
  return {
    notifyNeedsYou: p.notifyNeedsYou,
    notifyTurnDone: p.notifyTurnDone,
    notifyTurnFailed: p.notifyTurnFailed,
    notifySystem: p.notifySystem,
  };
}

type Config =
  | { kind: "loading" }
  | { kind: "failed"; code: ErrorCode }
  | { kind: "ready"; config: PushConfig };

// failed puts a refused action's sentence up as an error notice in the
// action's slot; the action clears it when tried again.
function failed(slot: string, title: string, body: string) {
  show(slot, { title, body, icon: "alert", error: true });
}

// This browser's on, off and test share one slot.
const DEVICE_SLOT = "push-device";

type Busy = "on" | "off" | "test" | null;

// NotificationsSection is the Settings section for push notifications: this
// browser's subscription (on, off, a test) and which kinds the owner gets
// on every device, each switch saved at once.
export function NotificationsSection({ initial }: { initial: Profile }) {
  const { t } = useTranslation("notifications");
  return (
    <section className="set-sec" aria-labelledby="set-notifications">
      <div>
        <h2 id="set-notifications">{t("title")}</h2>
        <p className="sec-hint">{t("hint")}</p>
      </div>
      <div>
        <div className="conn">
          <Device />
          <KindSwitches initial={initial} />
        </div>
        <p className="set-note">{t("note")}</p>
      </div>
    </section>
  );
}

function Device() {
  const { t } = useTranslation("notifications");
  const [support] = useState(pushSupport);
  const [config, setConfig] = useState<Config>({ kind: "loading" });
  // This browser's endpoint; undefined while it is being read.
  const [endpoint, setEndpoint] = useState<string | null>();
  const [permission, setPermission] = useState<NotificationPermission>(() =>
    support === "supported" ? Notification.permission : "default",
  );
  const [busy, setBusy] = useState<Busy>(null);
  // The notice of the last dismissed permission prompt.
  const hint = useRef<string | null>(null);
  const fail = (body: string) =>
    failed(DEVICE_SLOT, t("actionFailed", { ns: "notify" }), body);

  useEffect(() => {
    let live = true;
    getPushConfig().then(
      (c) => {
        if (live) setConfig({ kind: "ready", config: c });
      },
      (err: unknown) => {
        if (live) setConfig({ kind: "failed", code: errorCode(err) });
      },
    );
    currentEndpoint().then(
      (e) => {
        if (live) setEndpoint(e);
      },
      () => {
        if (live) setEndpoint(null);
      },
    );
    return () => {
      live = false;
    };
  }, []);

  if (config.kind === "failed") {
    return (
      <SettingLine
        label={t("device")}
        tone="err"
        value={<span role="alert">{t(config.code, { ns: "errors" })}</span>}
      />
    );
  }
  if (config.kind === "loading" || endpoint === undefined) {
    return <SettingLine label={t("device")} />;
  }
  const { available, publicKey } = config.config;
  const on = endpoint !== null;

  const turnOn = () => {
    setBusy("on");
    clear(DEVICE_SLOT);
    // A dismissed prompt's hint goes with the next try.
    if (hint.current !== null) clear(hint.current);
    hint.current = null;
    // enablePush asks for permission before anything else is awaited.
    enablePush(publicKey)
      .then(
        (e) => {
          setPermission("granted");
          setEndpoint(e);
        },
        (err: unknown) => {
          if (err instanceof PushPermissionError) {
            setPermission(err.permission);
            if (err.permission !== "denied")
              hint.current = notify({
                title: t("dismissed"),
                body: "",
                icon: "info",
              });
            return;
          }
          fail(t(errorCode(err), { ns: "errors" }));
        },
      )
      .finally(() => setBusy(null));
  };
  const test = (e: string) => {
    setBusy("test");
    clear(DEVICE_SLOT);
    sendTestPush(e)
      .then(
        () => notify({ title: t("testSent"), body: "", icon: "check" }),
        (err: unknown) => {
          const code = errorCode(err);
          if (code === "not_found") {
            setEndpoint(null);
            fail(t("testGone"));
          } else if (code === "upstream") {
            fail(t("testRefused"));
          } else {
            fail(t(code, { ns: "errors" }));
          }
        },
      )
      .finally(() => setBusy(null));
  };
  const turnOff = () => {
    setBusy("off");
    clear(DEVICE_SLOT);
    disablePush()
      .then(
        () => setEndpoint(null),
        (err: unknown) => fail(t(errorCode(err), { ns: "errors" })),
      )
      .finally(() => setBusy(null));
  };

  // Why Turn on is not offered, if it is not.
  const blocked = !available
    ? t("serverOff")
    : support === "needsInstall"
      ? t("needsInstall")
      : support === "unsupported"
        ? t("unsupported")
        : permission === "denied"
          ? t("denied")
          : null;

  return (
    <SettingLine
      label={t("device")}
      value={on ? t("deviceOn") : t("deviceOff")}
      tone={on ? undefined : "muted"}
      note={!on && blocked !== null ? blocked : undefined}
      control={
        on ? (
          <>
            {available && (
              <button
                type="button"
                className="btn sm"
                disabled={busy !== null}
                onClick={() => test(endpoint)}
              >
                {t("sendTest")}
              </button>
            )}
            <button
              type="button"
              className="btn sm"
              disabled={busy !== null}
              onClick={turnOff}
            >
              {t("turnOff")}
            </button>
          </>
        ) : (
          blocked === null && (
            <button
              type="button"
              className="btn sm"
              disabled={busy !== null}
              onClick={turnOn}
            >
              {t("turnOn")}
            </button>
          )
        )
      }
    />
  );
}

// KindSwitches saves each switch on change; a refused save puts it back.
function KindSwitches({ initial }: { initial: Profile }) {
  const { t } = useTranslation("notifications");
  const [kinds, setKinds] = useState(() => kindsOf(initial));
  // The switches whose save is in flight: each holds until its answer, and
  // an answer sets its own switch alone (it may be older than another's).
  const saving = useRef(new Set<Kind>());
  const [held, setHeld] = useState<ReadonlySet<Kind>>(() => new Set());
  const hold = (field: Kind, on: boolean) => {
    if (on) saving.current.add(field);
    else saving.current.delete(field);
    setHeld(new Set(saving.current));
  };
  const toggle = (field: Kind, value: boolean) => {
    if (saving.current.has(field)) return;
    const slot = `push-kind-${field}`;
    clear(slot);
    hold(field, true);
    setKinds((k) => ({ ...k, [field]: value }));
    updateProfile({ [field]: value }).then(
      (p) => {
        hold(field, false);
        setKinds((k) => ({ ...k, [field]: p[field] }));
      },
      (err: unknown) => {
        hold(field, false);
        setKinds((k) => ({ ...k, [field]: !value }));
        failed(
          slot,
          t("actionFailed", { ns: "notify" }),
          t(errorCode(err), { ns: "errors" }),
        );
      },
    );
  };

  const n = KINDS.filter(({ field }) => kinds[field]).length;
  const total = formatNumber(KINDS.length);
  return (
    <DisclosureRow
      label={t("kinds")}
      value={
        n === KINDS.length
          ? t("kindsAll", { total })
          : t("kindsSome", { n: formatNumber(n), total })
      }
      tone={n === 0 ? "muted" : undefined}
      hint={t("kindsHint")}
    >
      <div className="field notify-kinds">
        {KINDS.map(({ field, label, hint }) => (
          <label className="check" key={field}>
            <input
              type="checkbox"
              checked={kinds[field]}
              disabled={held.has(field)}
              onChange={(e) => toggle(field, e.target.checked)}
            />
            <span className="box" aria-hidden="true">
              <Icon name="check" />
            </span>
            <span className="grow">
              <span className="t">{t(label)}</span>
              {hint && <span className="d">{t(hint)}</span>}
            </span>
          </label>
        ))}
      </div>
    </DisclosureRow>
  );
}
