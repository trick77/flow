import { useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";

import { errorCode, updateSession } from "../api";
import type { ErrorCode, SessionSummary } from "../api/types.gen";
import { useSessionTitle } from "../shell/sessionTitle";
import { shownStatus, statusKey, type Shown } from "../sidebar/status";
import { SessionLink } from "../timeline/SessionLink";
import type { Trail } from "./Stations";

// The fields of a continue's answer the session list takes at once; the
// app stream brings them too, later.
export type Continued = Pick<SessionSummary, "mode"> &
  Partial<Pick<SessionSummary, "modeCap" | "specContinuedAt">>;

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
// and no plan waits: what builds it. Continued, it is the session's own
// state (buildState), its body the sessions built from the spec when there
// are any (the thread goes in it too, Stations). With a build started from
// the spec, it runs while one is under way, else it is the newest one's
// state; its body lists the builds, and once none is under way the three
// ways again (another build). Otherwise it waits on the owner with the
// three ways (BuildChoice). Undefined before.
export function buildTrail(
  session: Shown &
    Pick<SessionSummary, "kind" | "specApprovedAt" | "specContinuedAt">,
  o: {
    name: string;
    waitFact: string;
    hereFact: string;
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
  if (session.specContinuedAt)
    return {
      key: "build",
      name: o.name,
      fact: o.hereFact,
      state: buildState(session),
      at: session.specContinuedAt,
      body: o.builds.length > 0 ? o.list : undefined,
    };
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

// BuildChoice is the waiting Build station's body: three cards, each a way
// to build the approved spec. Continue here lifts the session's cap (a mode
// change to auto, the server's continue) and starts the building at once
// (build: no message to type); the two others open the new
// session page on this spec. Only Continue here is the accent: the one way
// that acts at once.
export function BuildChoice({
  sessionId,
  model,
  onContinued,
  onStart,
}: {
  sessionId: string;
  // The session's model, as the catalog names it.
  model: string;
  onContinued?: (fields: Continued) => void;
  onStart?: (orchestrated: boolean) => void;
}) {
  const { t } = useTranslation("course");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<ErrorCode | null>(null);
  const go = () => {
    setBusy(true);
    setError(null);
    updateSession(sessionId, { mode: "auto", build: true }).then(
      (s) => {
        setBusy(false);
        const { mode, modeCap, specContinuedAt } = s.summary;
        onContinued?.({
          mode,
          ...(modeCap !== undefined ? { modeCap } : {}),
          ...(specContinuedAt !== undefined ? { specContinuedAt } : {}),
        });
      },
      (err: unknown) => {
        setBusy(false);
        setError(errorCode(err));
      },
    );
  };
  return (
    <div className="bc" role="group" aria-label={t("build.choices")}>
      <div className="bc-card">
        <div className="bc-h">{t("build.here", { model })}</div>
        <p className="bc-d">{t("build.hereText", { model })}</p>
        <div className="bc-a">
          <button
            type="button"
            className="btn primary"
            disabled={busy}
            aria-busy={busy || undefined}
            onClick={go}
          >
            {t("build.continue")}
          </button>
        </div>
        {error && (
          <p className="bc-err" role="alert">
            {t("build.failed")} {t(error, { ns: "errors" })}
          </p>
        )}
      </div>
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
