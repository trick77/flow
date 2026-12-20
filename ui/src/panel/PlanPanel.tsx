import { useTranslation } from "react-i18next";

import { ErrorBoundary } from "../shell/ErrorBoundary";
import type { ShownPlan } from "../timeline/fold";
import { CopyButton, Markdown } from "../timeline/Markdown";
import { PlanStatus } from "../timeline/PlanCard";
import { SessionLink } from "../timeline/SessionLink";
import { PanelFrame } from "./PanelFrame";

// PlanPanel is the session's latest plan beside the timeline, read-only:
// its state (waiting, approved and the mode, kept planning, not answered)
// and the plan as Markdown, wherever the timeline is scrolled. A build shows
// the approved spec it works by, with its version and a link to the spec
// session. An open plan, waiting also after its turn ended, is decided in its
// card. It reads nothing from the server: the plan is the stream's.
export function PlanPanel({
  plan,
  onClose,
  overlay = false,
  narrow = false,
}: {
  plan: ShownPlan;
  onClose: () => void;
  overlay?: boolean;
  narrow?: boolean;
}) {
  const { t } = useTranslation("panel");
  const { text, item, spec } = plan;
  return (
    <PanelFrame
      label={t("planLabel")}
      title={t("plan")}
      onClose={onClose}
      overlay={overlay}
      narrow={narrow}
      actions={
        <CopyButton text={text} label={t("copyPlan")} className="icon-btn" />
      }
    >
      <div className="rp-meta rp-plan-meta">
        {item && <PlanStatus item={item} />}
        {spec && (
          <>
            <span>
              {t("specCardApproved", { ns: "timeline" })}
              {spec.version !== undefined && spec.version > 0 && (
                <>
                  {t("separator", { ns: "timeline" })}
                  {t("specVersion", { ns: "common", n: spec.version })}
                </>
              )}
            </span>
            <SessionLink id={spec.sessionId} className="u-spec-link">
              {t("specCardOpen", { ns: "timeline" })}
            </SessionLink>
          </>
        )}
      </div>
      <ErrorBoundary label={t("planBroken")} resetKey={plan.key}>
        <div className="answer plan-body rp-plan">
          <Markdown text={text} criteria />
        </div>
      </ErrorBoundary>
    </PanelFrame>
  );
}
