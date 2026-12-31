import type { TFunction } from "i18next";
import { useTranslation } from "react-i18next";

import type { DeployProjectTarget } from "../api/types.gen";
import {
  deployKey,
  deployTone,
  deployTrouble,
  deployView,
  plainVersion,
  UNASKED,
  type DeployRunState,
} from "./model";
import type { Deploys } from "./useDeploys";
import "./deploy.css";

export interface DeployText {
  // The line's words: head, what stands under it, that a service behind its
  // release is down or unhealthy too, why the agent would not deploy it, and
  // what still runs after a failed deploy; "" says nothing.
  head: string;
  sub: string;
  trouble: string;
  refused: string;
  still: string;
  // The table's: the version that runs in a column of its own, so state leaves
  // it out. notes stand under state.
  runs: string;
  state: string;
  notes: string[];
  // The button's label; absent, there is nothing to deploy.
  action?: string;
}

// deployText is what a target's line in a session and its row on the Projects
// page say.
export function deployText(
  t: DeployProjectTarget,
  run: DeployRunState | undefined,
  tr: TFunction<"deploy">,
): DeployText {
  const view = deployView(t, run);
  const now = t.target.version
    ? plainVersion(t.target.version)
    : tr("noVersion");
  const release = t.release ? plainVersion(t.release) : "";
  let head: string;
  let sub: string;
  let runs = now;
  // Whether the row's state is the head; else it is what stands under it.
  let byHead = true;
  switch (view.kind) {
    case "deploying":
      head = view.version
        ? tr("deploying", { v: plainVersion(view.version) })
        : tr("deployingAny");
      sub = tr("waiting");
      break;
    case "deployed":
      // The targets are older than the deploy: their version is not what runs.
      runs = view.version ? plainVersion(view.version) : "";
      head = view.version ? tr("running", { v: runs }) : tr("deployedAny");
      sub = tr("healthy");
      byHead = !view.version;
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
      byHead = false;
      break;
    case "current": {
      const { state, health } = t.target;
      head = tr("running", { v: now });
      sub = view.lastFailed
        ? tr("healthyLater")
        : state !== "running"
          ? tr("notRunning")
          : !health
            ? tr("noHealth")
            : health === "healthy"
              ? tr("healthy")
              : tr("health", { health });
      byHead = false;
    }
  }
  const wrong = view.kind === "behind" ? deployTrouble(t) : undefined;
  const trouble =
    wrong === "down"
      ? tr("notRunning")
      : wrong === "unhealthy"
        ? tr("health", { health: t.target.health })
        : "";
  const refused =
    view.kind === "behind" && !t.target.deployable
      ? t.target.reason === UNASKED
        ? tr("unasked")
        : tr("notDeployable", { reason: t.target.reason ?? "?" })
      : "";
  const still =
    view.kind === "failed" && t.target.version ? tr("still", { v: now }) : "";
  const act =
    (view.kind === "behind" || view.kind === "failed") &&
    t.release !== undefined &&
    t.target.deployable;
  return {
    head,
    sub,
    trouble,
    refused,
    still,
    runs,
    state: byHead ? head : sub,
    notes: [byHead ? sub : "", trouble, refused, still].filter(Boolean),
    action: !act
      ? undefined
      : view.kind === "failed"
        ? tr("again")
        : tr("deploy", { v: release }),
  };
}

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
  const { head, sub, trouble, refused, still, action } = deployText(t, run, tr);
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
        className={`dep-dot dep-${deployTone(t, run)}`}
        aria-hidden="true"
      />
      <div className="dep-txt" role="status">
        <div className="dep-head">{head}</div>
        {sub && <div className="dep-sub">{sub}</div>}
        {trouble && <div className="dep-sub">{trouble}</div>}
        {refused && <div className="dep-sub">{refused}</div>}
        {still && <div className="dep-sub">{still}</div>}
        <div className="dep-sub dep-where">
          {tr("where", {
            service: `${t.target.project}/${t.target.service}`,
            server: t.server.name,
          })}
        </div>
      </div>
      {action && (
        <button
          type="button"
          className="btn primary"
          onClick={() => onStart(t)}
        >
          {action}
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
