import type { TFunction } from "i18next";
import { useId, type ReactNode } from "react";
import { useTranslation } from "react-i18next";

import type { SessionSummary } from "../api/types.gen";
import { isSpec, specReady } from "../shell/specs";
export type BuildWay = "simple" | "orchestrated";

// Trail is a step after the course's, kept by the view rather than the
// course (a spec session's Build): it waits on the owner (its body shows
// above the composer), is not due yet (pending), or is done.
export interface Trail {
  key: string;
  name: string;
  fact: string;
  state: "wait" | "pending" | "done";
  at?: string;
  body?: ReactNode;
}

// buildTrail is a spec session's Build step: the ways to build it while
// it is ready (choice), the build it went to once built (buildTitle, when
// listed). A revision is never built on its own: its approved plan goes to
// the build it was written for, the station says whether it went yet.
// Still to come while a plan waits or nothing is approved; undefined in a
// session that is no spec.
export function buildTrail(
  s: Pick<
    SessionSummary,
    | "kind"
    | "status"
    | "specApprovedAt"
    | "builtBy"
    | "revisionOf"
    | "revisionSentAt"
  >,
  t: TFunction<"course">,
  o: { buildTitle?: string; choice: ReactNode },
): Trail | undefined {
  if (!isSpec(s)) return undefined;
  const base = { key: "build", name: t("build.name") };
  if (s.revisionOf) {
    return s.revisionSentAt
      ? { ...base, fact: t("build.sent"), state: "done", at: s.revisionSentAt }
      : { ...base, fact: t("build.willSend"), state: "pending" };
  }
  if (s.builtBy) {
    return {
      ...base,
      fact: o.buildTitle
        ? t("build.builtIn", { title: o.buildTitle })
        : t("build.built"),
      state: "done",
    };
  }
  if (!specReady(s) || s.status === "plan")
    return { ...base, fact: t("build.later"), state: "pending" };
  return {
    ...base,
    fact: t("build.wait"),
    state: "wait",
    at: s.specApprovedAt,
    body: o.choice,
  };
}

// BuildChoice is the waiting Build station's body: two cards, each a way to
// build the approved spec, opening the new session page on this spec. While
// the spec session works (busy: a turn sent after the approval) the server
// refuses a build; the buttons are off and say why, as its refusal does.
export function BuildChoice({
  onStart,
  busy = false,
}: {
  onStart?: (way: BuildWay) => void;
  busy?: boolean;
}) {
  const { t } = useTranslation("course");
  const note = useId();
  const card = (way: BuildWay) => (
    <div className="bc-card">
      <div className="bc-h">{t(`build.${way}`)}</div>
      <p className="bc-d">{t(`build.${way}Text`)}</p>
      <div className="bc-a">
        <button
          type="button"
          className={way === "simple" ? "btn primary" : "btn"}
          aria-label={`${t("build.start")}: ${t(`build.${way}`)}`}
          aria-describedby={busy ? note : undefined}
          disabled={busy}
          onClick={() => onStart?.(way)}
        >
          {t("build.start")}
        </button>
      </div>
    </div>
  );
  return (
    <div className="bc" role="group" aria-label={t("build.choices")}>
      {card("simple")}
      {card("orchestrated")}
      {busy && (
        <p className="bc-busy" id={note} role="status">
          {t("build.busy")}
        </p>
      )}
    </div>
  );
}
