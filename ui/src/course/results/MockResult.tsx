import { useTranslation } from "react-i18next";

import type { CourseMockFile } from "../../api/types.gen";
import { formatNumber } from "../../i18n/format";
import { clear, show } from "../../notify";
import { openPreview } from "../../preview/openPreview";
import { Mark } from "../Dot";

// MockResult is the mock station's result: a line per page per round, the
// newest round first, older rounds dimmed; a page the session's files
// preview serves opens there.
export function MockResult({
  sessionId,
  mocks,
}: {
  sessionId: string;
  mocks: readonly CourseMockFile[];
}) {
  const { t } = useTranslation("course");
  if (mocks.length === 0) return null;
  const newest = Math.max(...mocks.map((m) => m.round));
  // Newest round first; a round's files in the order written.
  const lines = mocks
    .map((m, i) => ({ m, i }))
    .sort((a, b) => b.m.round - a.m.round || a.i - b.i)
    .map(({ m }) => m);
  // Inside the click: openPreview opens the tab before its await. A failure
  // says why in the session's preview notice slot.
  const open = (to: string) => {
    const slot = `preview-open-${sessionId}`;
    clear(slot);
    void openPreview(sessionId, 0, to).then((r) => {
      if (r === "opened") return;
      show(slot, {
        title: t("actionFailed", { ns: "notify" }),
        body:
          r === "blocked"
            ? t("popupBlocked", { ns: "preview" })
            : `${t("openFailed", { ns: "preview" })} ${t(r, { ns: "errors" })}`,
        icon: "alert",
        error: true,
      });
    });
  };
  return (
    <div className="rs-mocks">
      {lines.map((m) => (
        <div
          key={`${m.round}:${m.file}`}
          className={"rs-mockl" + (m.round < newest ? " old" : "")}
        >
          <Mark kind={m.open ? "run" : "done"} size={12} />
          <span className="rs-rd">{t("res.round", { n: m.round })}</span>
          <span className="rs-fl">
            <code>{m.file}</code>
            {!m.open && (
              <>
                {t("res.sep")}
                <span className="rs-add">
                  +{formatNumber(m.added ?? 0)}
                </span>{" "}
                <span className="rs-del">−{formatNumber(m.removed ?? 0)}</span>
              </>
            )}
          </span>
          {m.to !== undefined ? (
            <button
              type="button"
              className="rs-link"
              onClick={() => open(m.to as string)}
            >
              {t("res.openPreview")}
            </button>
          ) : (
            <span />
          )}
        </div>
      ))}
    </div>
  );
}
