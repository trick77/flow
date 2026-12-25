import { useState } from "react";
import { useTranslation } from "react-i18next";

import { overrideCourse } from "../api";
import type { Course } from "../api/types.gen";
import { Dot } from "./Dot";
import { firstRepo, refused, repoName, short, stepOf } from "./model";
import type { Say } from "./WaitLine";
import "./course.css";

// RefusalCard is the one place Flow stops the agent: shown while its merge
// waits for a stamp. Either button also tells the orchestrator: ask for what
// is missing, or let this commit through once.
export function RefusalCard({
  sessionId,
  course,
  say,
}: {
  sessionId: string;
  course: Course;
  say: Say;
}) {
  const { t } = useTranslation("course");
  const [passing, setPassing] = useState(false);
  const [passFailed, setPassFailed] = useState(false);
  // This card sent a message: say's failure is its own, not a wait line's.
  const [told, setTold] = useState(false);
  // say holds the buttons until the message shows, so a second click does
  // not send it again.
  const busy = passing || say.held;
  // What failed: the pass itself, or only the message telling the agent.
  const failed = passFailed
    ? "override"
    : told && say.failed
      ? "message"
      : null;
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
  // The host marks what the refusal missed (missing; a review whose fixes
  // want one more stays stale, as does a gate pushed before HEAD moved; one
  // whose last run failed on HEAD failed): a step it did not miss is no part
  // of it.
  const reviewMissing = review?.state === "missing";
  const reviewStale = review?.state === "stale";
  const gateMissing =
    gate?.state === "missing" ||
    gate?.state === "stale" ||
    gate?.state === "failed";
  const missing = [
    ...(reviewMissing ? [t("missingReview")] : []),
    ...(reviewStale
      ? [
          review.cut || !review.count
            ? t("missingSecondReviewCut")
            : t("missingSecondReview", { count: review.count }),
        ]
      : []),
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

  const tell = (text: string) => {
    setPassFailed(false);
    setTold(true);
    say.say(text);
  };
  const pass = () => {
    setPassing(true);
    setPassFailed(false);
    setTold(false);
    overrideCourse(sessionId, at ?? "")
      .then(
        () =>
          tell(
            multi
              ? t("overrideTextIn", { head, repo: name })
              : t("overrideText", { head }),
          ),
        () => setPassFailed(true),
      )
      .finally(() => setPassing(false));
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
  // The review comes first: its fixes need a push anyway.
  const ask = reviewMissing
    ? { label: t("askReview"), text: t("askReviewText") }
    : reviewStale
      ? { label: t("askSecondReview"), text: t("askSecondReviewText") }
      : { label: t("askPush"), text: askPush };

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
          onClick={() => tell(ask.text)}
        >
          {ask.label}
        </button>
        {own && (
          <button
            type="button"
            className="cs-btn"
            disabled={busy}
            onClick={pass}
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
