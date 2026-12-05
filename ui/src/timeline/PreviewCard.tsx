import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import type { ErrorCode } from "../api/types.gen";
import { formatNumber } from "../i18n/format";
import {
  openPreview,
  portStatus,
  readsOf,
  usePreviewSession,
} from "../preview";
import type { PreviewItem } from "./fold";

// MAX_FILES: file buttons on a card; the rest are in the header's list.
export const MAX_FILES = 6;

type Failure = ErrorCode | "popupBlocked";

// useWatchPorts tells the session's poll that a card with a port is on
// screen (in view where the browser can tell, mounted where it cannot): the
// ports are read often then, to show a stopped one soon.
function useWatchPorts(on: boolean) {
  const session = usePreviewSession();
  const watch = session?.watchPorts;
  const el = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!on || !watch) return;
    const node = el.current;
    if (!node || typeof IntersectionObserver === "undefined") return watch();
    let stop: (() => void) | undefined;
    const io = new IntersectionObserver(([entry]) => {
      if (entry?.isIntersecting) stop ??= watch();
      else {
        stop?.();
        stop = undefined;
      }
    });
    io.observe(node);
    return () => {
      io.disconnect();
      stop?.();
    };
  }, [on, watch]);
  return el;
}

// PreviewCard is a preview the agent handed the owner: a row per dev server
// address and a button per file, each opening it signed in, in a new tab,
// where the address leads. A port that a read taken after the card appeared
// finds not listening says so and opens no more (the shared poll's last
// read can predate a server just started); so does a stopped sandbox.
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
  const [copied, setCopied] = useState<string | null>(null);
  const hasPorts = item.ports.length > 0;
  const root = useWatchPorts(hasPorts);
  // The reads before the card appeared do not count; one is asked for now.
  const [since] = useState(() => readsOf(session));
  const refresh = session?.refresh;
  useEffect(() => {
    if (hasPorts) refresh?.();
  }, [hasPorts, refresh]);

  // Inside the click: openPreview opens the tab before its await.
  const open = (port: number, to?: string) => {
    setFailed(null);
    void openPreview(sessionId, port, to).then((r) => {
      if (r === "opened") return;
      setFailed(r === "blocked" ? "popupBlocked" : r);
    });
  };
  const copy = (url: string) => {
    void navigator.clipboard?.writeText(url).then(
      () => setCopied(url),
      () => undefined,
    );
  };

  const shown = item.files.slice(0, MAX_FILES);
  const more = item.files.length - shown.length;
  const count = item.files.length;
  const ports = [...new Set(item.ports.map((p) => p.port))];
  const titles = [
    ...ports.map((port) => t("previewPort", { port: String(port) })),
    ...(count > 0
      ? [t("previewFiles", { count, n: formatNumber(count) })]
      : []),
  ];

  return (
    <div className="card pv-card" ref={root}>
      <div className="card-h">
        <span className="card-title grow">{titles.join(t("separator"))}</span>
      </div>
      <div className="pv-card-b">
        {item.ports.map((p) => {
          const status = portStatus(session, p.port, since);
          const stopped = status === "stopped" || status === "down";
          return (
            <div className="pv-card-row" key={`p:${p.port}:${p.to}`}>
              <span className="mono card-sub pv-card-url">{p.url}</span>
              {stopped && (
                <span className="pv-card-stopped">
                  {status === "down"
                    ? t("sandboxDown", { ns: "preview" })
                    : t("previewStopped")}
                </span>
              )}
              <span className="pv-card-acts">
                <button
                  type="button"
                  className="btn sm"
                  disabled={stopped}
                  onClick={() => open(p.port, p.to)}
                >
                  {t("previewOpen")}
                </button>
                <button
                  type="button"
                  className="btn sm ghost"
                  onClick={() => copy(p.url)}
                >
                  {copied === p.url ? t("previewCopied") : t("previewCopy")}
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
                onClick={() => session?.openList()}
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
