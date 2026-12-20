import { useId, useState } from "react";
import { useTranslation } from "react-i18next";

import type { SessionSummary } from "../api/types.gen";
import { isSpec, specReady } from "../shell/specs";

export type BuildWay = "simple" | "orchestrated";

const WAYS: readonly BuildWay[] = ["orchestrated", "simple"];

type SpecState = Pick<
  SessionSummary,
  | "kind"
  | "status"
  | "specApprovedAt"
  | "builtBy"
  | "revisionOf"
  | "revisionSentAt"
>;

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

// BuildChoice is the waiting Build step's body: the ways to build the
// approved spec, the orchestrated one picked, and one button that opens the
// new session page on this spec. It shows only while the spec session runs no
// turn (buildWaits).
export function BuildChoice({
  onStart,
}: {
  onStart?: (way: BuildWay) => void;
}) {
  const { t } = useTranslation("course");
  const name = useId();
  const [way, setWay] = useState<BuildWay>("orchestrated");
  return (
    <div className="bc">
      <div role="radiogroup" aria-label={t("build.choices")}>
        {WAYS.map((w) => (
          <label key={w} className="bc-way">
            <input
              type="radio"
              name={name}
              checked={w === way}
              onChange={() => setWay(w)}
            />
            <span>
              {t(`build.${w}`)}
              <small>{t(`build.${w}Text`)}</small>
            </span>
          </label>
        ))}
      </div>
      <button
        type="button"
        className="btn primary"
        onClick={() => onStart?.(way)}
      >
        {t("build.start")}
      </button>
    </div>
  );
}
