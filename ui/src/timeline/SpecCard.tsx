import { useState } from "react";
import { useTranslation } from "react-i18next";

import type { MessageSpec } from "../contract/events.gen";
import { Icon } from "../shell/Icon";
import { Markdown } from "./Markdown";
import { SessionLink } from "./SessionLink";

// SpecCard is an approved spec a message carries: the one a build was
// started from, or a revision's start (base), over the first message; a
// revision's plan sent to the build later (approved), as a message of its
// own. One line (kind, title, version), the plan as the plan card renders
// it once unfolded, and a link to the spec session. Folded at first: the
// plan is long and the agent has read it already.
export function SpecCard({ spec }: { spec: MessageSpec }) {
  const { t } = useTranslation("timeline");
  const [open, setOpen] = useState(false);
  return (
    <div className={open ? "card u-spec open" : "card u-spec"}>
      <button
        type="button"
        className="u-spec-h"
        aria-expanded={open}
        onClick={() => setOpen((o) => !o)}
      >
        <Icon name="sheet" className="u-spec-ic" />
        <span className="u-spec-t">
          <span className="u-spec-k">
            {t(
              spec.revision === "approved"
                ? "specCardRevised"
                : spec.revision === "base"
                  ? "specCardBase"
                  : "specCardKind",
            )}
          </span>
          {t("separator")}
          <span className="u-spec-title">{spec.title}</span>
          {spec.version !== undefined && spec.version > 0 && (
            <span className="u-spec-v">
              {t("separator")}
              {t("specVersion", { ns: "common", n: spec.version })}
            </span>
          )}
        </span>
        <span className="u-spec-q">{t("specCardApproved")}</span>
        <Icon name={open ? "chevDown" : "chevRight"} />
      </button>
      {open && (
        <>
          <div className="card-b answer plan-body">
            <Markdown text={spec.plan} criteria />
          </div>
          <div className="card-foot u-spec-foot">
            <SessionLink id={spec.sessionId} className="u-spec-link">
              {t("specCardOpen")}
            </SessionLink>
          </div>
        </>
      )}
    </div>
  );
}
