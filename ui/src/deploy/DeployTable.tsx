import type { TFunction } from "i18next";
import { useTranslation } from "react-i18next";

import type { DeployProjectTarget } from "../api/types.gen";
import { formatNumber } from "../i18n/format";
import { deployText } from "./DeployLine";
import {
  DEPLOY_TONES,
  deployKey,
  deployTone,
  deployTrouble,
  deployView,
  type DeployTone,
} from "./model";
import type { Deploys } from "./useDeploys";
import "./deploy.css";

const serviceOf = (t: DeployProjectTarget) =>
  `${t.target.project}/${t.target.service}`;

// DeployDot is a target's state as a dot, its words for the pointer and for a
// screen reader.
function DeployDot({ tone, label }: { tone: DeployTone; label: string }) {
  return (
    <span
      className={`dep-dot dep-${tone}`}
      role="img"
      aria-label={label}
      title={label}
    />
  );
}

// dueText names what needs attention, the most urgent first; "" where all is
// calm.
function dueText(
  targets: readonly DeployProjectTarget[],
  runs: Deploys["runs"],
  tr: TFunction<"deploy">,
): string {
  const n = {
    failed: 0,
    down: 0,
    unhealthy: 0,
    behind: 0,
    refused: 0,
    deploying: 0,
  };
  for (const t of targets) {
    const { kind } = deployView(t, runs[deployKey(t)]);
    if (kind === "failed" || kind === "deploying") n[kind]++;
    if (kind === "behind") n[t.target.deployable ? "behind" : "refused"]++;
    // Both: a service can be down and behind its release.
    const trouble = deployTrouble(t);
    if (trouble && (kind === "behind" || kind === "current")) n[trouble]++;
  }
  const said = (count: number) => ({ count, n: formatNumber(count) });
  return [
    n.failed && tr("sumFailed", said(n.failed)),
    n.down && tr("sumDown", said(n.down)),
    n.unhealthy && tr("sumUnhealthy", said(n.unhealthy)),
    n.behind && tr("sumBehind", said(n.behind)),
    n.refused && tr("sumRefused", said(n.refused)),
    n.deploying && tr("sumDeploying", said(n.deploying)),
  ]
    .filter(Boolean)
    .join(", ");
}

// DeploySummary is a project's targets in short: a dot each, the most urgent
// first, and what needs attention, else where they run.
export function DeploySummary({
  targets,
  deploys,
}: {
  targets: readonly DeployProjectTarget[];
  deploys: Deploys;
}) {
  const { t: tr } = useTranslation("deploy");
  if (targets.length === 0) return <span className="dep-nil">–</span>;
  const dots = targets
    .map((t) => {
      const run = deploys.runs[deployKey(t)];
      const { runs, state, trouble } = deployText(t, run, tr);
      // The dot's words say why it is red.
      const label = trouble ? `${trouble}. ${state}` : state;
      return { t, tone: deployTone(t, run), runs, state: label };
    })
    .sort(
      (a, b) => DEPLOY_TONES.indexOf(a.tone) - DEPLOY_TONES.indexOf(b.tone),
    );
  const due = dueText(targets, deploys.runs, tr);
  const servers = [...new Set(targets.map((t) => t.server.name))].join(", ");
  // One version for all, and known.
  const shared =
    targets.every((t) => t.target.version) &&
    dots.every((d) => d.runs === dots[0].runs)
      ? dots[0].runs
      : "";
  const on = { count: targets.length, n: formatNumber(targets.length) };
  return (
    <span className="dep-sum">
      <span className="dep-dots">
        {dots.map((d) => (
          <DeployDot
            key={deployKey(d.t)}
            tone={d.tone}
            label={tr("dot", {
              service: serviceOf(d.t),
              server: d.t.server.name,
              state: d.state,
            })}
          />
        ))}
      </span>
      <span className={due ? `dep-ink-${dots[0].tone}` : "dep-calm"}>
        {due ||
          (shared
            ? tr("sumOnVersion", { ...on, servers, v: shared })
            : tr("sumOn", { ...on, servers }))}
      </span>
    </span>
  );
}

// DeployTable is a project's targets, a line each, with the button that deploys
// it at once. In the order they came: sorted by urgency, a line would leave the
// pointer that just clicked its button.
export function DeployTable({
  targets,
  deploys,
}: {
  targets: readonly DeployProjectTarget[];
  deploys: Deploys;
}) {
  const { t: tr } = useTranslation("deploy");
  return (
    <table className="dep-table" aria-label={tr("table")}>
      <thead>
        <tr>
          <th scope="col">
            <span className="sr">{tr("colStatus")}</span>
          </th>
          <th scope="col">{tr("colService")}</th>
          <th scope="col">{tr("colServer")}</th>
          <th scope="col">{tr("colRuns")}</th>
          <th scope="col">{tr("colState")}</th>
          <th scope="col">
            <span className="sr">{tr("colAction")}</span>
          </th>
        </tr>
      </thead>
      <tbody>
        {targets.map((t) => {
          const run = deploys.runs[deployKey(t)];
          const tone = deployTone(t, run);
          const { runs, state, notes, action } = deployText(t, run, tr);
          return (
            <tr key={deployKey(t)}>
              <td className="dep-c-dot">
                <DeployDot tone={tone} label={state} />
              </td>
              <td className="dep-c-svc mono">{serviceOf(t)}</td>
              <td className="dep-c-srv">{t.server.name}</td>
              <td className="dep-c-runs">{runs}</td>
              <td className="dep-c-state">
                <div role="status">
                  <div className={`dep-ink-${tone}`}>{state}</div>
                  {notes.length > 0 && (
                    <div className="dep-notes">
                      {notes.map((n) => (
                        <span key={n}>{n}</span>
                      ))}
                    </div>
                  )}
                </div>
              </td>
              <td className="dep-c-act">
                {action && (
                  <button
                    type="button"
                    className="btn sm primary"
                    aria-label={tr("actionOf", {
                      action,
                      service: serviceOf(t),
                      server: t.server.name,
                    })}
                    onClick={() => deploys.start(t)}
                  >
                    {action}
                  </button>
                )}
              </td>
            </tr>
          );
        })}
      </tbody>
    </table>
  );
}
