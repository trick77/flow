import { useTranslation } from "react-i18next";

import type { CourseRelease } from "../../api/types.gen";
import { Mark } from "../Dot";
import { timeOf } from "../model";

// runId is the last path segment of a run's address.
export function runId(run: string): string {
  const parts = run.replace(/\/+$/, "").split("/");
  return parts[parts.length - 1] ?? run;
}

// ReleaseResult is the cycle's release: the version large when the command
// named one, that the release command ended ok, when it started and the
// Actions run it printed. A release the host found by its tag on origin
// (tagged) says so instead: no command of the session ran.
export function ReleaseResult({ release }: { release: CourseRelease }) {
  const { t } = useTranslation("course");
  const ok = release.tagged ? t("res.releaseTag") : t("res.releaseOk");
  const meta = (
    <>
      {t(release.tagged ? "res.found" : "res.started", {
        at: timeOf(release.at),
      })}
      {release.run && (
        <>
          {t("res.sep")}
          <a href={release.run} target="_blank" rel="noopener noreferrer">
            {t("res.runLink", { id: runId(release.run) })}
          </a>
        </>
      )}
    </>
  );
  if (release.version)
    return (
      <div className="rs-release">
        <span className="rs-ver">{release.version}</span>
        <span className="rs-meta">
          <span className="rs-ok">{ok}</span>
          <br />
          {meta}
        </span>
      </div>
    );
  return (
    <div className="rs-line stack">
      <Mark kind="done" size={12} />
      <span className="rs-txt rs-ok">{ok}</span>
      <span className="rs-tail rs-meta-tail">{meta}</span>
    </div>
  );
}
