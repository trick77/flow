import { useTranslation } from "react-i18next";

import type { DeployProjectTarget } from "../api/types.gen";
import {
  deployKey,
  deployView,
  plainVersion,
  UNASKED,
  type DeployRunState,
} from "./model";
import type { Deploys } from "./useDeploys";
import "./deploy.css";

const tone = {
  deploying: "run",
  deployed: "ok",
  failed: "err",
  behind: "sun",
  current: "ok",
} as const;

// DeployLine is one target: what runs, what is released, and the owner's
// button that deploys it. The click deploys at once, so the line names the
// server and the service.
export function DeployLine({
  target: t,
  run,
  onStart,
  framed = false,
}: {
  target: DeployProjectTarget;
  run?: DeployRunState;
  onStart: (t: DeployProjectTarget) => void;
  // framed: stands on its own, in a session or a schedule's run.
  framed?: boolean;
}) {
  const { t: tr } = useTranslation("deploy");
  const view = deployView(t, run);
  const now = t.target.version
    ? plainVersion(t.target.version)
    : tr("noVersion");
  const release = t.release ? plainVersion(t.release) : "";
  const runs =
    t.target.state !== "running"
      ? tr("notRunning")
      : t.target.health && t.target.health !== "healthy"
        ? tr("health", { health: t.target.health })
        : t.target.health
          ? tr("healthy")
          : "";
  const bad = t.target.state !== "running" || t.target.health === "unhealthy";
  let head: string;
  let sub: string;
  switch (view.kind) {
    case "deploying":
      head = view.version
        ? tr("deploying", { v: plainVersion(view.version) })
        : tr("deployingAny");
      sub = tr("waiting");
      break;
    case "deployed":
      head = view.version
        ? tr("running", { v: plainVersion(view.version) })
        : tr("deployedAny");
      sub = tr("healthy");
      break;
    case "failed":
      head = view.version
        ? tr("failed", { v: plainVersion(view.version) })
        : tr("failedAny");
      sub = view.code
        ? view.code === "conflict"
          ? tr("busy")
          : tr("notStarted")
        : view.reason || tr("noReason");
      break;
    case "behind":
      head = tr("running", { v: now });
      sub = view.lastFailed
        ? tr("behindFailed", { v: release })
        : tr("behind", { v: release });
      break;
    case "current":
      head = tr("running", { v: now });
      sub = view.lastFailed ? tr("healthyLater") : runs;
  }
  const act =
    (view.kind === "behind" || view.kind === "failed") &&
    t.release !== undefined &&
    t.target.deployable;
  const refused =
    view.kind === "behind" && !t.target.deployable
      ? t.target.reason === UNASKED
        ? tr("unasked")
        : tr("notDeployable", { reason: t.target.reason ?? "?" })
      : "";
  return (
    <div
      className={framed ? "dep-line framed" : "dep-line"}
      role="group"
      aria-label={tr("label", {
        service: `${t.target.project}/${t.target.service}`,
        server: t.server.name,
      })}
    >
      <span
        className={`dep-dot dep-${view.kind === "current" && bad ? "err" : tone[view.kind]}`}
        aria-hidden="true"
      />
      <div className="dep-txt" role="status">
        <div className="dep-head">{head}</div>
        {sub && <div className="dep-sub">{sub}</div>}
        {refused && <div className="dep-sub">{refused}</div>}
        {view.kind === "failed" && t.target.version && (
          <div className="dep-sub">{tr("still", { v: now })}</div>
        )}
        <div className="dep-sub dep-where">
          {tr("where", {
            service: `${t.target.project}/${t.target.service}`,
            server: t.server.name,
          })}
        </div>
      </div>
      {act && (
        <button
          type="button"
          className="btn primary"
          onClick={() => onStart(t)}
        >
          {view.kind === "failed" ? tr("again") : tr("deploy", { v: release })}
        </button>
      )}
    </div>
  );
}

// DeployLines are a list's targets, one line each.
export function DeployLines({
  targets,
  deploys,
  framed,
}: {
  targets: readonly DeployProjectTarget[];
  deploys: Deploys;
  framed?: boolean;
}) {
  return targets.map((t) => (
    <DeployLine
      key={deployKey(t)}
      target={t}
      run={deploys.runs[deployKey(t)]}
      onStart={deploys.start}
      framed={framed}
    />
  ));
}
