import type { ReactNode } from "react";
import { useTranslation } from "react-i18next";

import type { SessionSummary } from "../api/types.gen";
import { useSessionTitle } from "../shell/sessionTitle";
import { shownStatus, statusKey, type Shown } from "../sidebar/status";
import { SessionLink } from "../timeline/SessionLink";
import type { Trail } from "./Stations";

// buildState is what a building session says of the build: under way while
// it works or waits for the owner (a question, an approval, a plan: the
// building is not over, that session asks), failed when its turn did, else
// done.
export function buildState(s: Shown): "run" | "failed" | "done" {
  const st = shownStatus(s);
  if (st === "failed") return "failed";
  return st === "idle" || st === "done" ? "done" : "run";
}

// buildTrail is a spec session's Build station once its plan is approved
// and no plan waits: what builds it. With a build started from the spec, it
// runs while one is under way, else it is the newest one's state; its body
// lists the builds, and once none is under way the ways again (another
// build). Otherwise it waits on the owner with the ways (BuildChoice).
// Undefined before.
export function buildTrail(
  session: Pick<SessionSummary, "kind" | "specApprovedAt" | "status">,
  o: {
    name: string;
    waitFact: string;
    // The fact of a station whose builds are other sessions: the one under
    // way, else the newest, in that one's state.
    builtFact: (
      build: SessionSummary,
      state: "run" | "failed" | "done",
    ) => string;
    choice: ReactNode;
    // The list of the builds (BuiltFrom).
    list: ReactNode;
    builds: readonly SessionSummary[];
  },
): Trail | undefined {
  if (session.kind !== "spec" || !session.specApprovedAt) return undefined;
  if (session.status === "plan") return undefined;
  if (o.builds.length > 0) {
    const newest = o.builds[o.builds.length - 1];
    const running = [...o.builds]
      .reverse()
      .find((b) => buildState(b) === "run");
    const shown = running ?? newest;
    const state = buildState(shown);
    return {
      key: "build",
      name: o.name,
      fact: o.builtFact(shown, state),
      state,
      at: state === "run" ? shown.createdAt : shown.lastActivityAt,
      body:
        state === "run" ? (
          o.list
        ) : (
          <>
            {o.list}
            {o.choice}
          </>
        ),
    };
  }
  return {
    key: "build",
    name: o.name,
    fact: o.waitFact,
    state: "wait",
    at: session.specApprovedAt,
    body: o.choice,
  };
}

// BuildChoice is the waiting Build station's body: two cards, each a way to
// build the approved spec, opening the new session page on this spec.
export function BuildChoice({
  onStart,
}: {
  onStart?: (orchestrated: boolean) => void;
}) {
  const { t } = useTranslation("course");
  return (
    <div className="bc" role="group" aria-label={t("build.choices")}>
      <div className="bc-card">
        <div className="bc-h">{t("build.simple")}</div>
        <p className="bc-d">{t("build.simpleText")}</p>
        <div className="bc-a">
          <button
            type="button"
            className="btn"
            aria-label={`${t("build.start")}: ${t("build.simple")}`}
            onClick={() => onStart?.(false)}
          >
            {t("build.start")}
          </button>
        </div>
      </div>
      <div className="bc-card">
        <div className="bc-h">{t("build.orchestrated")}</div>
        <p className="bc-d">{t("build.orchestratedText")}</p>
        <div className="bc-a">
          <button
            type="button"
            className="btn"
            aria-label={`${t("build.start")}: ${t("build.orchestrated")}`}
            onClick={() => onStart?.(true)}
          >
            {t("build.start")}
          </button>
        </div>
      </div>
    </div>
  );
}

// BuiltFrom lists the sessions started from this spec, each a link with its
// title and status; nothing when there are none.
export function BuiltFrom({
  sessions,
}: {
  sessions: readonly SessionSummary[];
}) {
  const { t } = useTranslation("course");
  const titleOf = useSessionTitle();
  if (sessions.length === 0) return null;
  return (
    <div className="bc-built">
      <p className="st-sub">{t("build.built")}</p>
      <ul>
        {sessions.map((s) => (
          <li key={s.id}>
            <SessionLink id={s.id} className="bc-link">
              {titleOf(s)}
            </SessionLink>
            <span className="bc-st">
              {t(statusKey(shownStatus(s)), { ns: "sidebar" })}
            </span>
          </li>
        ))}
      </ul>
    </div>
  );
}
