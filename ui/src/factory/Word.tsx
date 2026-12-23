import type { ReactNode } from "react";
import { useTranslation } from "react-i18next";

import { formatTime } from "../i18n/format";
import { Markdown } from "../timeline/Markdown";
import type { latest as LatestModel } from "./model";

export interface WordProps {
  latest: ReturnType<typeof LatestModel>;
  // The requests waiting on the owner: answered here as in the conversation.
  cards?: ReactNode;
  // The run waits on the owner.
  you: boolean;
  // The orchestrator works: without an answer yet, dots stand for it.
  working: boolean;
}

// Word is the orchestrator's latest word, at the station the run stands at:
// the owner's message it answers, quoted, and the whole answer, never cut
// (owner decision: too important for a side card). The last wrap-up stays
// under it when the owner asked on.
export function Word({ latest, cards, you, working }: WordProps) {
  const { t } = useTranslation("factory");
  const { said, you: asked, wrapUp } = latest;
  return (
    <section className={you ? "word you" : "word"} aria-label={t("latest")}>
      <div className="word-h">
        <span>{t("orchestrator")}</span>
        {said?.ts !== undefined && <span>{formatTime(new Date(said.ts))}</span>}
      </div>
      {asked && (
        <p className="word-q">
          <b>{t("youAt", { at: formatTime(new Date(asked.ts)) })}</b>{" "}
          {asked.text}
        </p>
      )}
      {said ? (
        <div className="answer">
          <Markdown text={said.text} />
        </div>
      ) : (
        working &&
        !cards && (
          <div className="dots" role="img" aria-label={t("statusWorking")}>
            <span />
            <span />
            <span />
          </div>
        )
      )}
      {cards}
      {wrapUp && (
        <div className="word-kept">
          <div className="word-h">
            <span>{t("wrapUp")}</span>
            {wrapUp.ts !== undefined && (
              <span>{formatTime(new Date(wrapUp.ts))}</span>
            )}
          </div>
          <div className="answer">
            <Markdown text={wrapUp.text} />
          </div>
        </div>
      )}
    </section>
  );
}
