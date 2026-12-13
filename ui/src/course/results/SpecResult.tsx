import { useTranslation } from "react-i18next";

import type { CourseSpec } from "../../api/types.gen";
import { SessionLink } from "../../timeline/SessionLink";
import { Mark } from "../Dot";

// SpecResult is the spec station's result in a build started from a spec:
// one quiet line, the way to the spec session that planned it.
export function SpecResult({ spec }: { spec: CourseSpec }) {
  const { t } = useTranslation("course");
  return (
    <div className="rs-line">
      <Mark kind="done" size={12} />
      <span className="rs-txt rs-muted">{t("res.specFrom")}</span>
      <SessionLink id={spec.sessionId} className="rs-link">
        {t("res.openSpec")}
      </SessionLink>
    </div>
  );
}
