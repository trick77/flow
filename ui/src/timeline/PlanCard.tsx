import { useState } from "react";
import { useTranslation } from "react-i18next";

import { errorCode, replyPlan } from "../api";
import type { ErrorCode, PlanAnswer } from "../api/types.gen";
import { aboveCap } from "../composer/catalog";
import { modeKeys } from "../composer/modes";
import type { PermissionMode } from "../contract/events.gen";
import { Icon } from "../shell/Icon";
import type { PlanItem } from "./fold";
import { CopyButton, Markdown } from "./Markdown";

// What the card offers until the catalog has loaded: the catalog's own list.
export const DEFAULT_MODES: readonly PermissionMode[] = ["plan", "auto"];

// continueMode is the mode an approved plan continues in: auto when the
// catalog offers it within the cap (a cap the contract does not list holds
// nothing back), else none, and the host picks (a cap of plan keeps the
// session planning).
export function continueMode(
  modes: readonly PermissionMode[],
  cap?: PermissionMode,
): PermissionMode | undefined {
  return modes.includes("auto") && !aboveCap("auto", cap) ? "auto" : undefined;
}

// PlanStatus is a plan's state in one line: waiting, or how it was decided.
// The card shows it once the plan is no longer open, the plan panel always.
export function PlanStatus({ item }: { item: PlanItem }) {
  const { t } = useTranslation("timeline");
  if (item.open) {
    return <span className="label-pill pill-sun">{t("awaitingApproval")}</span>;
  }
  return <Resolved item={item} />;
}

function Resolved({ item }: { item: PlanItem }) {
  const { t } = useTranslation("timeline");
  const r = item.resolved;
  if (r?.decision === "approved") {
    return (
      <div className="resolved">
        <Icon name="check" />
        <span className="what">
          {t("planApproved")}
          {r.mode && r.mode in modeKeys && (
            <>
              {t("separator")}
              {t("planApprovedMode", {
                mode: t(modeKeys[r.mode].label, { ns: "composer" }),
              })}
            </>
          )}
        </span>
      </div>
    );
  }
  if (r?.decision === "rejected") {
    return (
      <div className="resolved note">
        <Icon name="map" />
        <span className="what">
          {t("planRejected")}
          {r.feedback && (
            <>
              {t("separator")}
              {r.feedback}
            </>
          )}
        </span>
      </div>
    );
  }
  // Expired: another turn started before the owner answered. No failure.
  return (
    <div className="resolved note">
      <Icon name="map" />
      <span className="what">{t("planExpired")}</span>
    </div>
  );
}

// PlanCard shows the plan the agent presents, as Markdown, with Approve (in
// the mode the session continues in) and Keep planning (with feedback for
// the agent). It keeps them after its turn ended (a stopped host): the answer
// starts the session again. Once resolved, or once another turn started
// with the plan unanswered, it shrinks to one line.
export function PlanCard({
  item,
  sessionId,
  modes = DEFAULT_MODES,
  modeCap,
  bare = false,
}: {
  item: PlanItem;
  sessionId: string;
  // Decided elsewhere (the course's wait line under it): no buttons.
  bare?: boolean;
  // The catalog's modes, least to most permissive; the cap bounds them.
  modes?: readonly PermissionMode[];
  modeCap?: PermissionMode;
}) {
  const { t } = useTranslation("timeline");
  const [rejecting, setRejecting] = useState(false);
  const [feedback, setFeedback] = useState("");
  const [sent, setSent] = useState(false);
  const [error, setError] = useState<ErrorCode | null>(null);
  if (!item.open) return <Resolved item={item} />;

  const next = continueMode(modes, modeCap);
  const reply = (answer: PlanAnswer) => {
    setSent(true);
    setError(null);
    replyPlan(sessionId, item.request.requestId, answer).catch(
      (err: unknown) => {
        setSent(false);
        setError(errorCode(err));
      },
    );
  };
  const sendFeedback = () => {
    const text = feedback.trim();
    reply({
      decision: "rejected",
      ...(text === "" ? {} : { feedback: text }),
    });
  };

  return (
    <div className="card plan" data-testid={item.key}>
      <div className="card-h">
        <Icon name="map" className="file-ic" />
        <div className="grow">
          <div className="card-title">{t("plan")}</div>
        </div>
        <span className="label-pill pill-sun">{t("awaitingApproval")}</span>
        <CopyButton text={item.request.plan} label={t("copyPlan")} />
      </div>
      <div className="card-b answer plan-body">
        <Markdown text={item.request.plan} criteria />
      </div>
      {error && (
        <p className="card-error q-error" role="alert">
          {t(error, { ns: "errors" })}
        </p>
      )}
      {bare ? null : rejecting ? (
        <div className="card-foot plan-feedback">
          <textarea
            className="plan-fb"
            rows={2}
            aria-label={t("planFeedback")}
            placeholder={t("planFeedback")}
            value={feedback}
            readOnly={sent}
            autoFocus
            onChange={(e) => setFeedback(e.target.value)}
            onKeyDown={(e) => {
              if (e.repeat) return;
              // Safari: the Enter confirming an IME candidate comes after
              // compositionend, isComposing false, keyCode 229.
              if (e.nativeEvent.isComposing || e.nativeEvent.keyCode === 229) {
                return;
              }
              if (e.key !== "Enter" || e.shiftKey) return;
              e.preventDefault();
              // A bare rejection goes only through the button.
              if (!sent && feedback.trim() !== "") sendFeedback();
            }}
          />
          <div className="row-inline">
            <button
              className="btn primary"
              type="button"
              disabled={sent}
              onClick={sendFeedback}
            >
              {t("sendFeedback")}
            </button>
            <button
              className="btn ghost"
              type="button"
              disabled={sent}
              onClick={() => setRejecting(false)}
            >
              {t("cancel")}
            </button>
          </div>
        </div>
      ) : (
        <div className="card-foot">
          <button
            className="btn primary"
            type="button"
            disabled={sent}
            onClick={() =>
              reply(
                next
                  ? { decision: "approved", mode: next }
                  : { decision: "approved" },
              )
            }
          >
            {t("approvePlan")}
          </button>
          <button
            className="btn"
            type="button"
            disabled={sent}
            onClick={() => setRejecting(true)}
          >
            {t("keepPlanning")}
          </button>
        </div>
      )}
    </div>
  );
}
