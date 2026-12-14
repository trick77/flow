import { useTranslation } from "react-i18next";

import { Icon } from "./Icon";

// KindIcon goes before a title: a sheet for a spec session, a hammer for a
// session an orchestrated build started.
export function KindIcon({ kind }: { kind: "spec" | "build" }) {
  const { t } = useTranslation("common");
  const spec = kind === "spec";
  return (
    <span
      className={`k-ico ${kind}`}
      role="img"
      aria-label={t(spec ? "spec" : "build")}
      title={t(spec ? "specSession" : "buildSession")}
    >
      <Icon name={spec ? "sheet" : "hammer"} />
    </span>
  );
}
