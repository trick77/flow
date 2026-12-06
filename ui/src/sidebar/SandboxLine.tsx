import { useTranslation } from "react-i18next";

import { sandboxBusy, sandboxDot, sandboxStartable } from "../api";
import type { Sandbox } from "../api/types.gen";
import { sandboxLabelKey } from "../shell/Header";
import { Icon } from "../shell/Icon";
import { useSandboxStep } from "../shell/sandboxStep";
import { useSandboxStart } from "../shell/useSandboxStart";

// SandboxLine is the one sandbox at the sidebar's foot while it does not run
// or an operation runs on it: it serves every session, so its state sits
// beside all of them, not in one session's header. Running idle it shows
// nothing (the normal case, owner decision). Start for one that is down,
// Details (the Settings page) for a failed one, Settings while an operation
// runs; the running step on a line of its own (phones cut it after the
// label). compact: the rail's sandbox icon with the state's dot, its label
// in the title. Mount it with key={state:busy}: a new state clears the
// error.
export function SandboxLine({
  sandbox,
  compact = false,
  onOpenSettings,
}: {
  sandbox: Sandbox;
  compact?: boolean;
  onOpenSettings?: () => void;
}) {
  const { t } = useTranslation("sidebar");
  const { t: tShell } = useTranslation("shell");
  const stepText = useSandboxStep()(sandbox);
  const busy = sandboxBusy(sandbox);
  const { starting, failed, start } = useSandboxStart(
    `${sandbox.state}:${busy}`,
  );
  const label = starting
    ? tShell("sandboxStarting")
    : tShell(sandboxLabelKey(sandbox.state, busy));
  const full = stepText
    ? tShell("sandboxChipWithStep", { label, step: stepText })
    : label;
  const tone = starting ? "busy" : sandboxDot(sandbox);
  const dot = <span className="chip-dot" aria-hidden="true" />;
  if (compact) {
    const icon = (
      <>
        <Icon name="box" />
        {dot}
      </>
    );
    return (
      <div className="rail-col">
        {onOpenSettings ? (
          <button
            type="button"
            className={`icon-btn sb-sandbox-rail tone-${tone}`}
            aria-label={full}
            title={full}
            onClick={onOpenSettings}
          >
            {icon}
          </button>
        ) : (
          <span
            className={`icon-btn sb-sandbox-rail tone-${tone}`}
            role="img"
            aria-label={full}
            title={full}
          >
            {icon}
          </span>
        )}
      </div>
    );
  }
  const canStart =
    !starting && sandbox.state !== "failed" && sandboxStartable(sandbox);
  const action = canStart ? (
    <button type="button" onClick={start}>
      {t("sandboxStart")}
    </button>
  ) : onOpenSettings && !starting ? (
    <button type="button" onClick={onOpenSettings}>
      {sandbox.state === "failed" && !busy
        ? t("sandboxDetails")
        : t("sandboxSettings")}
    </button>
  ) : null;
  return (
    <div className={`sb-sandbox tone-${tone}`} title={full}>
      {dot}
      <span className="tx" role="status">
        <span>{label}</span>
        {stepText && <small>{stepText}</small>}
        {failed && (
          <span className="sb-sandbox-err" role="alert">
            {t(failed, { ns: "errors" })}
          </span>
        )}
      </span>
      {action}
    </div>
  );
}
