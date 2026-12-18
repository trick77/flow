import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { copyText } from "../pages/clipboard";
import { ErrorBoundary } from "../shell/ErrorBoundary";
import { Icon } from "../shell/Icon";
import type { PlanItem } from "../timeline/fold";
import { Markdown } from "../timeline/Markdown";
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
  // A copy's outcome, shown for a moment (as the other copy buttons).
  const [copy, setCopy] = useState<"idle" | "copied" | "failed">("idle");
  useEffect(() => {
    if (copy === "idle") return;
    const id = setTimeout(() => setCopy("idle"), 1500);
    return () => clearTimeout(id);
  }, [copy]);
  const text = plan.request.plan;
  const copyLabel =
    copy === "copied"
      ? t("planCopied")
      : copy === "failed"
        ? t("planCopyFailed")
        : t("copyPlan");
  return (
    <PanelFrame
      label={t("planLabel")}
      title={t("plan")}
      onClose={onClose}
      overlay={overlay}
      narrow={narrow}
      actions={
        <button
          type="button"
          className="icon-btn"
          aria-label={copyLabel}
          title={copyLabel}
          onClick={() =>
            void copyText(text).then((ok) => setCopy(ok ? "copied" : "failed"))
          }
        >
          <Icon
            key={copy}
            className={copy !== "idle" ? "swap" : undefined}
            name={
              copy === "copied" ? "check" : copy === "failed" ? "x" : "copy"
            }
          />
        </button>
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
