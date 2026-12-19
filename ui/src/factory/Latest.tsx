import { useTranslation } from "react-i18next";

import { formatTime } from "../i18n/format";
import type { latest as LatestModel } from "./model";

export function Latest({ latest }: { latest: ReturnType<typeof LatestModel> }) {
  const { t } = useTranslation("factory");
  const at = latest.said?.ts ?? latest.you?.ts;
  return (
    <div className="box-card">
      <div className="box-h">
        <span>{t("latest")}</span>
        {at !== undefined && <span>{formatTime(new Date(at))}</span>}
      </div>
      {latest.you || latest.said ? (
        <>
          {latest.you && (
            <p className="said-q">
              <b>
                {t("youAt", {
                  at: formatTime(new Date(latest.you.ts)),
                })}
              </b>{" "}
              {latest.you.text}
            </p>
          )}
          {latest.said && <p className="said">{latest.said.text}</p>}
        </>
      ) : (
        <p className="said quiet">{t("nothingYet")}</p>
      )}
    </div>
  );
}
