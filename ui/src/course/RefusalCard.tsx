import { useState } from "react";
import { useTranslation } from "react-i18next";

import { overrideCourse, sendMessage } from "../api";
import type { Course } from "../api/types.gen";
import { Dot } from "./Dot";
import { firstRepo, refused, repoName, short, stepOf } from "./model";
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
  // The refused merge: with several repositories, the one of the repository
  // the command merges in. course.head is the first repository's HEAD;
  // another one's is the HEAD its merge was refused on (the step's commit).
  // The pass holds for that commit, whichever repository it is in.
  const merge = course.steps.find(
    (s) => s.id === "merge" && s.state === "refused",
  );
  if (!merge || !refused(course)) return null;
  const repo = merge.repo;
  const multi = repo !== undefined;
  const name = repoName(repo ?? "");
  const first = !multi || repo === firstRepo(course);
  const at = first ? course.head : merge.commit;
  if (first && !at) return null;
  // own: the commit to name and let through is known.
  const own = !!at;
  const head = short(at);
  const review = stepOf(course, "code_review");
  const gate = stepOf(course, "gate", repo);
  // The host marks what the refusal missed (missing; a gate pushed before
  // HEAD moved stays stale, one whose last run failed on HEAD failed): a
  // step it did not miss is no part of it.
  const reviewMissing = review?.state === "missing";
  const gateMissing =
    gate?.state === "missing" ||
    gate?.state === "stale" ||
    gate?.state === "failed";
  const missing = [
    ...(reviewMissing ? [t("missingReview")] : []),
    ...(gateMissing
      ? [own ? t("missingGate", { head }) : t("missingGateIn", { repo: name })]
      : []),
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
      await overrideCourse(sessionId, at ?? "");
    } catch {
      setFailed("override");
      return;
    }
    await say(
      multi
        ? t("overrideTextIn", { head, repo: name })
        : t("overrideText", { head }),
    );
  };
  const count = missing.length;
  const title = !multi
    ? t("cardTitle", { count, head })
    : own
      ? t("cardTitleIn", { count, head, repo: name })
      : t("cardTitleInNoHead", { count, repo: name });
  const askPush = !multi
    ? t("askPushText")
    : t("askPushTextIn", { repo: name });

  return (
    <div className="cs-card" role="region" aria-label={t("step.merge")}>
      <h5>
        <span className="refused">
          <Dot state="refused" />
        </span>
        {title}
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
            run(() => say(reviewMissing ? t("askReviewText") : askPush))
          }
        >
          {reviewMissing ? t("askReview") : t("askPush")}
        </button>
        {own && (
          <button
            type="button"
            className="cs-btn"
            disabled={busy}
            onClick={() => run(pass)}
          >
            {t("override", { head })}
          </button>
        )}
      </div>
      {(own || failed) && (
        <p className="cs-fine" role={failed ? "alert" : undefined}>
          {failed === "override"
            ? t("overrideFailed")
            : failed === "message"
              ? t("messageFailed")
              : t("overrideFine", { head })}
        </p>
      )}
    </div>
  );
}
