import { useContext, useMemo } from "react";
import { useTranslation } from "react-i18next";

import { aboveCap } from "../composer/catalog";
import { modeKeys } from "../composer/modes";
import type { PermissionMode } from "../contract/events.gen";
import { formatList, formatNumber } from "../i18n/format";
import { Icon } from "../shell/Icon";
import { planCounts } from "../spec/model";
import type { PlanItem } from "./fold";
import { CopyButton, Markdown } from "./Markdown";
import { SpecPlans, type SpecPlansView } from "./SpecPlans";
import { usePlanReply } from "./usePlanReply";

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

interface PlanCardProps {
  item: PlanItem;
  sessionId: string;
  // Decided elsewhere (the course's wait line under it): no buttons.
  bare?: boolean;
  // The catalog's modes, least to most permissive; the cap bounds them.
  modes?: readonly PermissionMode[];
  modeCap?: PermissionMode;
}

// PlanCard shows the plan the agent presents, as Markdown, with Approve (in
// the mode the session continues in) and Keep planning (with feedback for
// the agent). It keeps them after its turn ended (a stopped host): the answer
// starts the session again. Once resolved, or once another turn started
// with the plan unanswered, it shrinks to one line. In a spec session the
// plan stands on the Spec page, the card here is short.
export function PlanCard(props: PlanCardProps) {
  const plans = useContext(SpecPlans);
  const { t } = useTranslation("timeline");
  const { item, bare = false } = props;
  if (plans) return <PlanBrief {...props} plans={plans} />;
  if (!item.open) return <Resolved item={item} />;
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
      {!bare && <PlanReply {...props} />}
    </div>
  );
}

const PILLS = {
  approved: ["planPillApproved", "label-pill pill-ok"],
  rejected: ["planPillChanges", "label-pill"],
  expired: ["planPillExpired", "label-pill"],
} as const;

function PlanBrief({
  plans,
  ...props
}: PlanCardProps & { plans: SpecPlansView }) {
  const { t } = useTranslation("timeline");
  const { item, bare = false } = props;
  const version = plans.versions.get(item.key);
  const { units, criteria } = useMemo(
    () => planCounts(item.request.plan),
    [item.request.plan],
  );
  const size = [
    units > 0 ? t("planUnits", { count: units }) : "",
    criteria > 0 ? t("planCriteria", { count: criteria }) : "",
  ].filter((s) => s !== "");
  const [pill, look] = item.open
    ? (["awaitingApproval", "label-pill pill-sun"] as const)
    : PILLS[item.resolved?.decision ?? "expired"];
  const feedback = item.resolved?.feedback;
  return (
    <div className="card plan plan-brief" data-testid={item.key}>
      <div className="card-h">
        <Icon name="map" className="file-ic" />
        <div className="grow">
          <div className="card-title">
            {version === undefined
              ? t("plan")
              : t("planVersion", { n: formatNumber(version) })}
          </div>
          {size.length > 0 && (
            <div className="plan-size">{formatList(size)}</div>
          )}
        </div>
        <span className={look}>{t(pill)}</span>
        {plans.shown === item.key && (
          <button type="button" className="btn sm" onClick={plans.open}>
            {t("openSpec")}
          </button>
        )}
      </div>
      {feedback && <p className="plan-said">{feedback}</p>}
      {item.open && !bare && <PlanReply {...props} />}
    </div>
  );
}

// PlanReply is the card's foot while the plan waits on the owner.
function PlanReply({
  item,
  sessionId,
  modes = DEFAULT_MODES,
  modeCap,
}: PlanCardProps) {
  const { t } = useTranslation("timeline");
  const reply = usePlanReply(sessionId, item);
  const { decided, error } = reply;
  return (
    <>
      {error && (
        <p className="card-error q-error" role="alert">
          {t(error, { ns: "errors" })}
        </p>
      )}
      {reply.asking ? (
        <div className="card-foot plan-feedback">
          <textarea
            className="plan-fb"
            rows={2}
            aria-label={t("planFeedback")}
            placeholder={t("planFeedback")}
            value={reply.feedback}
            readOnly={decided}
            autoFocus
            onChange={(e) => reply.setFeedback(e.target.value)}
            onKeyDown={reply.onFeedbackKey}
          />
          <div className="row-inline">
            <button
              className="btn primary"
              type="button"
              disabled={decided}
              onClick={reply.sendFeedback}
            >
              {t("sendFeedback")}
            </button>
            <button
              className="btn ghost"
              type="button"
              disabled={decided}
              onClick={() => reply.setAsking(false)}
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
            disabled={decided}
            onClick={() => reply.approve(continueMode(modes, modeCap))}
          >
            {t("approvePlan")}
          </button>
          <button
            className="btn"
            type="button"
            disabled={decided}
            onClick={() => reply.setAsking(true)}
          >
            {t("keepPlanning")}
          </button>
        </div>
      )}
    </>
  );
}
