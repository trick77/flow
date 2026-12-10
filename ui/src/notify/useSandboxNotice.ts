import { useEffect, useRef } from "react";
import { useTranslation } from "react-i18next";

import { sandboxBusy, sandboxStartable } from "../api";
import type { Sandbox } from "../api/types.gen";
import { sandboxLabelKey } from "../shell/Header";
import { useSandboxStep } from "../shell/sandboxStep";
import { useSandboxStart } from "../shell/useSandboxStart";
import { clear, notify, show, type Notice } from "./store";

// SLOT is the one sandbox's place in the stack.
const SLOT = "sandbox";

// useSandboxNotice tells the one sandbox's state in the notice stack: it
// serves every session, so it sits beside all of them. While an operation
// runs (or a start was asked) a notice with the running step stays, updated
// in place, with Settings unless that page is open already (its actions start
// most operations); when it ends running, "Sandbox running" shows for a while.
// Failed stays with its error and Details (the Settings page, again left off
// there); down (stopped,
// none, an operation that did not finish) stays with Start. Running idle
// with nothing before it (page load, reconnect) shows nothing. Dismissed,
// it stays away until the state (state:busy) changes. A refused start is a
// notice of its own.
export function useSandboxNotice(
  sandbox: Sandbox | null | undefined,
  openSettings: () => void,
  onSettings = false,
): void {
  const { t } = useTranslation("shell");
  const { t: tSide } = useTranslation("sidebar");
  const { t: tSettings } = useTranslation("settings");
  const stepOf = useSandboxStep();
  const sb = sandbox ?? undefined;
  const busy = sandboxBusy(sb);
  const key = sb ? `${sb.state}:${busy}` : "";
  const { starting, failed, start } = useSandboxStart(key);

  // The actions reach the latest callbacks: the effect below runs on the
  // sandbox's state, not on every render.
  const latest = useRef({ openSettings, start });
  useEffect(() => {
    latest.current = { openSettings, start };
  });

  // The words the notice says, worked out here so the effect runs only when
  // they change.
  const stepText = stepOf(sb) ?? "";
  const label = sb ? t(sandboxLabelKey(sb.state, busy)) : "";
  const code = sb?.errorCode;
  const errorText = !code
    ? ""
    : code === "sandbox_setup_failed"
      ? tSettings("sandboxSetupFailed")
      : t(code, { ns: "errors" });
  const startable = sandboxStartable(sb);
  const state = sb?.state;

  // wasBusy: an operation (or a start) was shown, so running idle next is
  // news. dismissed: the state key the owner closed the notice at.
  const wasBusy = useRef(false);
  const dismissed = useRef<string | null>(null);
  // kind names a showing: a new one gets a new seq (enters anew, its clock
  // starts again); the step changing within one does not.
  const kind = useRef<string | null>(null);
  const seq = useRef(0);

  useEffect(() => {
    if (state === undefined) {
      wasBusy.current = false;
      kind.current = null;
      clear(SLOT);
      return;
    }
    if (dismissed.current !== null && dismissed.current !== key) {
      dismissed.current = null;
    }
    const put = (
      k: string,
      n: Omit<Notice, "seq">,
      ms: number | null | undefined,
    ) => {
      if (kind.current !== k) {
        kind.current = k;
        seq.current += 1;
      }
      show(
        SLOT,
        { ...n, seq: seq.current },
        {
          ms,
          onDismiss: () => {
            dismissed.current = key;
            kind.current = null;
            clear(SLOT);
          },
        },
      );
    };
    const settings = {
      label: tSide("sandboxSettings"),
      run: () => latest.current.openSettings(),
    };

    if (busy || starting) {
      wasBusy.current = true;
      if (dismissed.current === key) return;
      put(
        `busy:${key}:${starting}`,
        {
          title: starting && !busy ? t("sandboxStarting") : label,
          body: stepText,
          icon: "box",
          actions: onSettings ? undefined : [settings],
        },
        null,
      );
      return;
    }
    if (state === "warm") {
      const news = wasBusy.current;
      wasBusy.current = false;
      // "Sandbox running" already up: a re-run while still warm and idle
      // (a step's text going) leaves it to its own timer.
      if (!news && kind.current === "ready" && dismissed.current !== key) {
        return;
      }
      if (!news || dismissed.current === key) {
        kind.current = null;
        clear(SLOT);
        return;
      }
      put(
        "ready",
        { title: t("sandboxChipWarm"), body: "", icon: "check" },
        undefined,
      );
      return;
    }
    wasBusy.current = false;
    if (dismissed.current === key) {
      kind.current = null;
      clear(SLOT);
      return;
    }
    if (state === "failed") {
      put(
        `failed:${key}`,
        {
          title: label,
          body: errorText,
          icon: "alert",
          error: true,
          actions: onSettings
            ? undefined
            : [
                {
                  label: tSide("sandboxDetails"),
                  run: () => latest.current.openSettings(),
                },
              ],
        },
        null,
      );
      return;
    }
    put(
      `down:${key}`,
      {
        title: label,
        body: "",
        icon: "box",
        actions: startable
          ? [
              {
                label: tSide("sandboxStart"),
                run: () => latest.current.start(),
              },
            ]
          : undefined,
      },
      null,
    );
  }, [
    state,
    busy,
    key,
    starting,
    label,
    stepText,
    errorText,
    startable,
    onSettings,
    t,
    tSide,
  ]);

  // A refused start says why, once per refusal.
  useEffect(() => {
    if (failed === null) return;
    notify({
      title: tSide("actionFailed", { ns: "notify" }),
      body: tSide(failed, { ns: "errors" }),
      icon: "alert",
      error: true,
    });
  }, [failed, tSide]);

  useEffect(() => () => clear(SLOT), []);
}
