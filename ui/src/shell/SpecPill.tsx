import { useTranslation } from "react-i18next";

// SpecPill marks a spec session, in the header and on its sidebar row.
export function SpecPill() {
  const { t } = useTranslation("common");
  return (
    <span className="spec-pill" title={t("specSession")}>
      {t("specPill")}
    </span>
  );
}
