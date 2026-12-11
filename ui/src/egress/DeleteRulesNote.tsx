import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";

import { listEgressRules } from "../api";
import type { EgressRule } from "../api/types.gen";
import { formatNumber } from "../i18n/format";
import "./egress.css";

// DeleteRulesNote is the line in a project's delete dialog: the network rules
// the project asked for first go with it. Nothing while they are read, when
// there are none, or when they could not be read.
export function DeleteRulesNote({
  projectId,
  name,
}: {
  projectId: string;
  name: string;
}) {
  const { t } = useTranslation("egress");
  const [rules, setRules] = useState<EgressRule[]>([]);
  useEffect(() => {
    let alive = true;
    listEgressRules().then(
      (all) => {
        if (alive) setRules(all.filter((r) => r.projectId === projectId));
      },
      () => {},
    );
    return () => {
      alive = false;
    };
  }, [projectId]);
  if (rules.length === 0) return null;
  const hosts = rules
    .map((r) =>
      t(r.verdict === "allow" ? "ruleAllowed" : "ruleBlocked", {
        host: r.pattern,
      }),
    )
    .join(", ");
  return (
    <p className="eg-delete-note">
      {t("deleteRules", {
        count: rules.length,
        n: formatNumber(rules.length),
        name,
        hosts,
      })}
    </p>
  );
}
