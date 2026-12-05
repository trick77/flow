import { useState } from "react";
import { useTranslation } from "react-i18next";

import type { ErrorCode } from "../api/types.gen";
import { formatNumber } from "../i18n/format";
import { openPreview, portListening, usePreviewSession } from "../preview";
import type { PreviewItem } from "./fold";

// MAX_FILES: file buttons on a card; the rest are in the header's list.
export const MAX_FILES = 6;

type Failure = ErrorCode | "popupBlocked";

// PreviewCard is a preview the agent handed the owner: a button per dev
// server port and per file, each opening it signed in, in a new tab. A port
// the session's poll no longer finds listening says so and opens no more.
export function PreviewCard({
  item,
  sessionId,
}: {
  item: PreviewItem;
  sessionId: string;
}) {
  const { t } = useTranslation("timeline");
  const session = usePreviewSession();
  const [failed, setFailed] = useState<Failure | null>(null);
  const [copied, setCopied] = useState<number | null>(null);

  // Inside the click: openPreview opens the tab before its await.
  const open = (port: number, to?: string) => {
    setFailed(null);
    void openPreview(sessionId, port, to).then((r) => {
      if (r === "opened") return;
      setFailed(r === "blocked" ? "popupBlocked" : r);
    });
  };
  const copy = (port: number, url: string) => {
    void navigator.clipboard?.writeText(url).then(
      () => setCopied(port),
      () => undefined,
    );
  };

  const shown = item.files.slice(0, MAX_FILES);
  const more = item.files.length - shown.length;
  const count = item.files.length;
  const titles = [
    ...item.ports.map((p) => t("previewPort", { port: String(p.port) })),
    ...(count > 0
      ? [t("previewFiles", { count, n: formatNumber(count) })]
      : []),
  ];

  return (
    <div className="card pv-card">
      <div className="card-h">
        <span className="card-title grow">{titles.join(t("separator"))}</span>
      </div>
      <div className="pv-card-b">
        {item.ports.map((p) => {
          const stopped = portListening(session, p.port) === false;
          return (
            <div className="pv-card-row" key={`p:${p.port}`}>
              <span className="mono card-sub pv-card-url">{p.url}</span>
              {stopped && (
                <span className="pv-card-stopped">{t("previewStopped")}</span>
              )}
              <span className="pv-card-acts">
                <button
                  type="button"
                  className="btn sm"
                  disabled={stopped}
                  onClick={() => open(p.port)}
                >
                  {t("previewOpen")}
                </button>
                <button
                  type="button"
                  className="btn sm ghost"
                  onClick={() => copy(p.port, p.url)}
                >
                  {copied === p.port ? t("previewCopied") : t("previewCopy")}
                </button>
              </span>
            </div>
          );
        })}
        {count > 0 && (
          <div className="pv-card-files">
            {shown.map((f) => (
              <button
                key={`f:${f.to}`}
                type="button"
                className="btn sm"
                title={f.to}
                onClick={() => open(0, f.to)}
              >
                {t("previewOpenFile", { label: f.label })}
              </button>
            ))}
            {more > 0 && (
              <button
                type="button"
                className="btn sm ghost"
                disabled={!session}
                onClick={() => session?.setList({ open: true, note: false })}
              >
                {t("previewMore", { n: formatNumber(more) })}
              </button>
            )}
          </div>
        )}
        {failed && (
          <p className="pv-card-err" role="alert">
            {failed === "popupBlocked"
              ? t("popupBlocked", { ns: "preview" })
              : `${t("openFailed", { ns: "preview" })} ${t(failed, { ns: "errors" })}`}
          </p>
        )}
      </div>
    </div>
  );
}
