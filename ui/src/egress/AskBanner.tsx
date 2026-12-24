import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { answerEgressAsk, errorCode } from "../api";
import type { EgressAnswerKind, EgressAsk } from "../api/types.gen";
import { formatNumber } from "../i18n/format";
import "./egress.css";

// left is the time until at as m:ss, never below 0:00.
export function left(at: string, now: number): string {
  const s = Math.max(0, Math.ceil((Date.parse(at) - now) / 1000));
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, "0")}`;
}

// TimeLeft is the time a question stays open, counting down. Mount it per
// question (key): its clock starts at the question's arrival, not at the
// last tick of the one before.
function TimeLeft({ at }: { at: string }) {
  const { t } = useTranslation("egress");
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const timer = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(timer);
  }, []);
  return (
    <span className="eg-left" aria-live="off">
      {t("left", { time: left(at, now) })}
    </span>
  );
}

// ASK_BANNER_ID is the banner's element: the sidebar's network row brings it
// into focus.
const ASK_BANNER_ID = "egress-asks";

// focusAskBanner moves the focus to the banner, not to an answer in it (a
// stray Enter must not allow a host). No banner: nothing happens.
export function focusAskBanner() {
  document.getElementById(ASK_BANNER_ID)?.focus();
}

// AskBanner is the open network questions, the oldest first: who wants to
// reach which host, the time the question stays open, and the answers — the
// pattern first when the question carries one (allowing it takes the whole
// domain's generated names), then this host alone, the hour and the block.
// The others wait behind it (their count shows). An answer taken drops the
// question at once; egress.settled drops it everywhere else.
export function AskBanner({
  asks,
  onAnswered,
}: {
  asks: EgressAsk[];
  onAnswered: (id: string) => void;
}) {
  const { t } = useTranslation("egress");
  const ask = asks[0];
  const [sending, setSending] = useState<string | null>(null);
  const [failed, setFailed] = useState<{ id: string; text: string } | null>(
    null,
  );
  if (!ask) return null;

  const answer = (kind: EgressAnswerKind) => {
    setSending(ask.id);
    setFailed(null);
    answerEgressAsk(ask.id, kind).then(
      () => {
        setSending(null);
        onAnswered(ask.id);
      },
      (err: unknown) => {
        setSending(null);
        setFailed({
          id: ask.id,
          text: t("answerFailed", {
            reason: t(errorCode(err), { ns: "errors" }),
          }),
        });
      },
    );
  };
  const named = ask.projectId !== undefined;
  const who = named
    ? [ask.projectName || ask.projectId, ask.sessionTitle]
        .filter(Boolean)
        .join(" › ")
    : t("sandbox");
  const busy = sending === ask.id;
  return (
    <div
      id={ASK_BANNER_ID}
      className="eg-banner"
      role="alert"
      aria-label={t("asks")}
      tabIndex={-1}
    >
      <div className="eg-banner-main">
        <p className="eg-banner-line">
          {t("wantsToReach", { who })}{" "}
          <code className="eg-host">
            {ask.host}:{ask.port}
          </code>
        </p>
        {ask.description && <p className="eg-banner-what">{ask.description}</p>}
        <p className="eg-banner-detail">
          {named
            ? t("askDetailSession", {
                project: ask.projectName || ask.projectId || "",
              })
            : t("askDetailSandbox")}
        </p>
        {failed?.id === ask.id && <p className="page-error">{failed.text}</p>}
      </div>
      <div className="eg-banner-acts">
        {ask.pattern ? (
          <>
            <button
              type="button"
              className="btn sm primary"
              disabled={busy}
              onClick={() => answer("pattern")}
            >
              {t("alwaysPattern", { pattern: ask.pattern })}
            </button>
            <button
              type="button"
              className="btn sm"
              disabled={busy}
              onClick={() => answer("always")}
            >
              {t("onlyHost")}
            </button>
          </>
        ) : (
          <button
            type="button"
            className="btn sm primary"
            disabled={busy}
            onClick={() => answer("always")}
          >
            {t("always")}
          </button>
        )}
        <button
          type="button"
          className="btn sm"
          disabled={busy}
          onClick={() => answer("hour")}
        >
          {t("hour")}
        </button>
        <button
          type="button"
          className="btn sm danger"
          disabled={busy}
          onClick={() => answer("block")}
        >
          {t("answerBlock")}
        </button>
        <TimeLeft key={ask.id} at={ask.expiresAt} />
        {asks.length > 1 && (
          <span className="eg-more">+{formatNumber(asks.length - 1)}</span>
        )}
      </div>
    </div>
  );
}
