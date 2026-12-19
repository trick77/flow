import { useTranslation } from "react-i18next";

import { ErrorBoundary } from "../shell/ErrorBoundary";
import type { PlanItem } from "../timeline/fold";
import { CopyButton, Markdown } from "../timeline/Markdown";
import { PlanStatus } from "../timeline/PlanCard";
import { PanelFrame } from "./PanelFrame";

// PlanPanel is the session's latest plan beside the timeline, read-only:
// its state (waiting, approved and the mode, kept planning, not answered)
// and the plan as Markdown, wherever the timeline is scrolled. An open plan,
// waiting also after its turn ended, is decided in its card. It reads nothing from the server: the plan is the
// stream's.
export function PlanPanel({
  plan,
  onClose,
  overlay = false,
  narrow = false,
}: {
  plan: PlanItem;
  onClose: () => void;
  overlay?: boolean;
  narrow?: boolean;
}) {
  const { t } = useTranslation("panel");
  const text = plan.request.plan;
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
        <PlanStatus item={plan} />
      </div>
      <ErrorBoundary label={t("planBroken")} resetKey={plan.key}>
        <div className="answer plan-body rp-plan">
          <Markdown text={text} criteria />
        </div>
      </ErrorBoundary>
    </PanelFrame>
  );
}
