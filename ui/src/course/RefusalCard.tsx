import { useState } from "react";
import { useTranslation } from "react-i18next";

import { overrideCourse, sendMessage } from "../api";
import type { Course } from "../api/types.gen";
import { Dot } from "./CourseLoops";
import { refused, short, stepOf } from "./model";
import "./course.css";

// RefusalCard is the one place Flow stops the agent: shown while its merge
// waits for a stamp. Either button also tells the orchestrator: ask for what
// is missing, or let this commit through once.
export function RefusalCard({
  sessionId,
  course,
}: {
  sessionId: string;
  course: Course;
}) {
  const { t } = useTranslation("course");
  const [busy, setBusy] = useState(false);
  // What failed: the pass itself, or only the message telling the agent.
  const [failed, setFailed] = useState<"override" | "message" | null>(null);
  if (!refused(course) || !course.head) return null;
  const head = short(course.head);
  const review = stepOf(course, "code_review");
  const gate = stepOf(course, "gate");
  // The host marks what the refusal missed (missing; a gate pushed before
  // HEAD moved stays stale): a step it did not miss is no part of it.
  const reviewMissing = review?.state === "missing";
  const gateMissing = gate?.state === "missing" || gate?.state === "stale";
  const missing = [
    ...(reviewMissing ? [t("missingReview")] : []),
    ...(gateMissing ? [t("missingGate", { head })] : []),
  ];
  // Nothing missing: the agent mended it, its next merge goes through.
  if (missing.length === 0) return null;
  const have = [
    ...(review?.state === "done"
      ? [t("haveReview", { commit: short(review.commit) })]
      : []),
    ...(gate?.state === "done"
      ? [t("haveGate", { commit: short(gate.commit) })]
      : []),
  ];

  const say = (text: string) =>
    sendMessage(sessionId, { clientId: crypto.randomUUID(), text });
  const run = (f: () => Promise<unknown>) => {
    setBusy(true);
    setFailed(null);
    f()
      .catch(() => setFailed("message"))
      .finally(() => setBusy(false));
  };
  const pass = async () => {
    try {
      await overrideCourse(sessionId, course.head ?? "");
    } catch {
      setFailed("override");
      return;
    }
    await say(t("overrideText", { head }));
  };

  return (
    <div className="cs-card" role="region" aria-label={t("step.merge")}>
      <h5>
        <span className="refused">
          <Dot state="refused" />
        </span>
        {t("cardTitle", { count: missing.length, head })}
      </h5>
      <p>{t("cardBody")}</p>
      <ul>
        {missing.map((m) => (
          <li key={m}>{m}</li>
        ))}
        {have.map((m) => (
          <li key={m} className="ok">
            {m}
          </li>
        ))}
      </ul>
      <div className="cs-acts">
        <button
          type="button"
          className="cs-btn pri"
          disabled={busy}
          onClick={() =>
            run(() =>
              say(reviewMissing ? t("askReviewText") : t("askPushText")),
            )
          }
        >
          {reviewMissing ? t("askReview") : t("askPush")}
        </button>
        <button
          type="button"
          className="cs-btn"
          disabled={busy}
          onClick={() => run(pass)}
        >
          {t("override", { head })}
        </button>
      </div>
      <p className="cs-fine" role={failed ? "alert" : undefined}>
        {failed === "override"
          ? t("overrideFailed")
          : failed === "message"
            ? t("messageFailed")
            : t("overrideFine", { head })}
      </p>
    </div>
  );
}
