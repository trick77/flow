import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { formatNumber } from "../i18n/format";
import {
  fullName,
  ImageTile,
  portStatus,
  readsOf,
  useOpenPreview,
  usePreviewSession,
} from "../preview";
import type { PreviewItem } from "./fold";
import { CopyButton } from "./Markdown";

// MAX_TILES: thumbnails on a card; with more images the last one counts the
// rest, which the viewer shows.
const MAX_TILES = 6;
// MAX_FILES: file buttons on a card; the rest are in the header's list.
const MAX_FILES = 6;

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

// PreviewCard is a preview the agent handed the owner: a thumbnail per image,
// opening the viewer; a button per other file and a row per dev server
// address, each opening it signed in, in a new tab, where the address leads.
// A port that a read taken after the card appeared finds not listening says
// so and opens no more (the shared poll's last read can predate a server
// just started); so does a stopped sandbox.
export function PreviewCard({
  item,
  sessionId,
}: {
  item: PreviewItem;
  sessionId: string;
}) {
  const { t } = useTranslation("timeline");
  const session = usePreviewSession();
  const hasPorts = item.ports.length > 0;
  const root = useWatchPorts(hasPorts);
  // The reads before the card appeared do not count; one is asked for now.
  const [since] = useState(() => readsOf(session));
  const refresh = session?.refresh;
  useEffect(() => {
    if (hasPorts) refresh?.();
  }, [hasPorts, refresh]);

  const preview = useOpenPreview(sessionId);
  const open = (port: number, to?: string) => {
    void preview.open(port, to).then((opened) => {
      // The header's list shows an opened stray at once.
      if (opened && port !== 0) refresh?.();
    });
  };

  const images = item.files.filter((f) => f.image);
  const tiles = images.slice(0, MAX_TILES);
  const hidden = images.length - tiles.length;
  // Without a session there is no viewer: the image opens like any file.
  const show = (index: number, tile: HTMLElement) => {
    if (session) session.openViewer(images, index, tile);
    else open(0, images[index].to);
  };

  const files = item.files.filter((f) => !f.image);
  const shown = files.slice(0, MAX_FILES);
  const more = files.length - shown.length;
  const ports = [...new Set(item.ports.map((p) => p.port))];
  const titles = [
    // Alone a port says what it is; beside files its number does.
    ...ports.map((port) =>
      item.files.length > 0
        ? t("port", { ns: "preview", port: String(port) })
        : t("previewPort", { port: String(port) }),
    ),
    ...(images.length > 0
      ? [
          t("previewImages", {
            count: images.length,
            n: formatNumber(images.length),
          }),
        ]
      : []),
    ...(files.length > 0
      ? [
          t("previewFiles", {
            count: files.length,
            n: formatNumber(files.length),
          }),
        ]
      : []),
  ];

  return (
    <div className="card pv-card" ref={root}>
      <div className="card-h">
        <span className="card-title grow">{titles.join(t("separator"))}</span>
      </div>
      <div className="pv-card-b">
        {tiles.length > 0 && (
          <div className="pv-thumbs">
            {tiles.map((f, i) => (
              <ImageTile
                key={f.to}
                sessionId={sessionId}
                image={f}
                epoch={session?.imageEpoch ?? 0}
                loads={session?.imageLoads.get(f.to)}
                more={hidden > 0 && i === MAX_TILES - 1 ? hidden + 1 : 0}
                onOpen={(tile) => show(i, tile)}
              />
            ))}
          </div>
        )}
        {files.length > 0 && (
          <div className="pv-card-files">
            {shown.map((f) => (
              <button
                key={`f:${f.to}`}
                type="button"
                className="btn sm"
                title={fullName(f.title, f.to)}
                onClick={() => open(0, f.to)}
              >
                <span className="pv-card-file">
                  {t("previewOpenFile", { label: f.title ?? f.label })}
                </span>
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
                <CopyButton
                  text={p.url}
                  label={t("previewCopy")}
                  className="btn sm ghost"
                />
              </span>
            </div>
          );
        })}
      </div>
    </div>
  );
}
