import type { TFunction } from "i18next";
import { useTranslation } from "react-i18next";

import type { SessionSummary } from "../api/types.gen";
import { isSpec, specReady } from "../shell/specs";
export type BuildWay = "simple" | "orchestrated";

type SpecState = Pick<
  SessionSummary,
  | "kind"
  | "status"
  | "specApprovedAt"
  | "builtBy"
  | "revisionOf"
  | "revisionSentAt"
>;

// buildFoot is where a spec's approved plan goes, as the foot of its work
// order's slip says it: a revision is never built on its own, its plan goes
// to the build it was written for (sent yet or not); a built spec names its
// build (buildTitle, when listed) and the model it runs on (buildModel, when
// listed). Undefined for a spec still to build and a session that is no spec.
export function buildFoot(
  s: SpecState,
  t: TFunction<"course">,
  buildTitle?: string,
  buildModel?: string,
): string | undefined {
  if (!isSpec(s)) return undefined;
  if (s.revisionOf)
    return s.revisionSentAt ? t("build.sent") : t("build.willSend");
  if (!s.builtBy) return undefined;
  if (!buildTitle) return t("build.built");
  return buildModel
    ? t("build.builtInOn", { title: buildTitle, model: buildModel })
    : t("build.builtIn", { title: buildTitle });
}

// buildWaits: a spec session's Build step waits on the owner's choice: its
// plan approved and none waiting, neither built nor a revision. The
// approval comes within the spec session's turn, which the server lets no
// build interrupt: not while it runs one (running), so the choice shows
// once it can be clicked. Nor while a plan or question waits for the
// owner's answer (status): its answer starts a turn on the spec session,
// which the server refuses once it is built.
export function buildWaits(s: SpecState, running: boolean): boolean {
  return (
    isSpec(s) &&
    !s.revisionOf &&
    !s.builtBy &&
    specReady(s) &&
    s.status !== "plan" &&
    s.status !== "question" &&
    !running
  );
}

// BuildChoice is the waiting Build step's body: two cards, each a way to
// build the approved spec, opening the new session page on this spec; the
// orchestrated way first, the default (primary button). It
// shows only while the spec session runs no turn (buildWaits).
export function BuildChoice({
  onStart,
}: {
  onStart?: (way: BuildWay) => void;
}) {
  const { t } = useTranslation("course");
  const card = (way: BuildWay) => (
    <div className="bc-card">
      <div className="bc-h">{t(`build.${way}`)}</div>
      <p className="bc-d">{t(`build.${way}Text`)}</p>
      <div className="bc-a">
        <button
          type="button"
          className={way === "orchestrated" ? "btn primary" : "btn"}
          aria-label={`${t("build.start")}: ${t(`build.${way}`)}`}
          onClick={() => onStart?.(way)}
        >
          {t("build.start")}
        </button>
      </div>
    </div>
  );
  return (
    <div className="bc" role="group" aria-label={t("build.choices")}>
      {card("orchestrated")}
      {card("simple")}
    </div>
  );
}
