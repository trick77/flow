import {
  useEffect,
  useRef,
  useState,
  type KeyboardEvent,
  type RefObject,
} from "react";
import { useTranslation } from "react-i18next";

import type { ErrorCode, Preview } from "../api/types.gen";
import { formatNumber } from "../i18n/format";
import { clear, show } from "../notify";
import { usePreviewSession, type PreviewAsk } from "./PreviewContext";
import { useOpenPreview } from "./useOpenPreview";
import { usePreviews } from "./usePreviews";
import "./preview.css";

// PreviewFile is a file of the session a preview can land on (to).
export interface PreviewFile {
  label: string;
  path: string;
}

// PreviewTargets is what can be opened: the session's ports (the server
// lists only listening ones) and the files; count: both together. error:
// the ports could not be read.
export interface PreviewTargets {
  ports: Preview[];
  files: PreviewFile[];
  count: number;
  error?: ErrorCode;
  // held: the ports an earlier view read, this one has not yet.
  held?: boolean;
  // refresh reads the ports again at once.
  refresh: () => void;
}

const NO_FILES: PreviewFile[] = [];

// usePreviewTargets reads the session's ports while enabled (usePreviews);
// null while previews are off or not read yet. With nothing to open it
// still answers: the button hints that previews exist.
export function usePreviewTargets(
  sessionId: string,
  enabled: boolean,
  files: PreviewFile[] = NO_FILES,
): PreviewTargets | null {
  // Under a PreviewProvider of this session the shared poll answers.
  const shared = usePreviewSession();
  const ctx = shared?.sessionId === sessionId ? shared : null;
  const own = usePreviews(sessionId, enabled && !ctx);
  const { state, refresh } = ctx ?? own;
  if (!enabled) return null;
  if (state.kind === "error") {
    return {
      ports: [],
      files,
      count: files.length,
      error: state.code,
      refresh,
    };
  }
  if (state.kind !== "ready") return null;
  // A stray (no session's, not opened here) is no target: cards and links
  // open it by its address, then it is one.
  const ports = state.items.filter((p) => !p.stray);
  return {
    ports,
    files,
    count: ports.length + files.length,
    held: state.reads === 0,
    refresh,
  };
}

// A second click within this is a double click: one tab. Not until the first
// open settled: its request can hang, and the button would be dead meanwhile.
const DOUBLE_CLICK_MS = 1000;

// LonePreview is the one thing to open: hint, what a click does, and open,
// to be called inside the click.
export interface LonePreview {
  hint: string;
  open: () => void;
}

// useLonePreview is the session's only target, opened without the list; null
// when the list has more to say: none or several targets, ports not read by
// this view yet or not readable, a target a signed-out preview page asked
// for. The ports may be a slow poll old, so each open reads them again.
export function useLonePreview(
  sessionId: string,
  targets: PreviewTargets | null,
): LonePreview | null {
  const { t } = useTranslation("preview");
  const shared = usePreviewSession();
  const asked = shared?.sessionId === sessionId && shared.askPending;
  const preview = useOpenPreview(sessionId);
  const openedAt = useRef(-Infinity);
  if (!targets || targets.count !== 1 || asked) return null;
  if (targets.error || targets.held) return null;
  const file = targets.files.length > 0 ? targets.files[0] : null;
  const port = file ? null : targets.ports[0];
  const hint = t("openOne", {
    target: file ? file.label : t("port", { port: String(port?.port) }),
  });
  return {
    // The list's badge says it otherwise.
    hint: port?.shared ? `${hint}. ${t("sharedHint")}` : hint,
    open: () => {
      const now = performance.now();
      if (now - openedAt.current < DOUBLE_CLICK_MS) return;
      openedAt.current = now;
      void preview.open(port?.port ?? 0, file?.path).then(targets.refresh);
    },
  };
}

// PreviewPopup is the list of targets under its button (anchor): a row per
// file and port opens it in a new tab. Up and Down move between the rows;
// Escape, a click outside and an opened tab close it, the focus goes back
// to the anchor.
export function PreviewPopup({
  sessionId,
  targets,
  anchor,
  onClose,
  className = "",
  ask = null,
}: {
  sessionId: string;
  targets: PreviewTargets;
  anchor: RefObject<HTMLButtonElement | null>;
  onClose: () => void;
  className?: string;
  // ask: the target a signed-out preview page asked for, the first row.
  ask?: PreviewAsk | null;
}) {
  const { t } = useTranslation("preview");
  const root = useRef<HTMLDivElement>(null);

  const close = () => {
    onClose();
    anchor.current?.focus();
  };
  const onCloseRef = useRef(onClose);
  useEffect(() => {
    onCloseRef.current = onClose;
  });

  useEffect(() => {
    root.current?.querySelector<HTMLElement>('[role="menuitem"]')?.focus();
  }, []);

  useEffect(() => {
    const onDown = (e: MouseEvent) => {
      const n = e.target as Node;
      if (root.current?.contains(n) || anchor.current?.contains(n)) return;
      // A press in the notice stack (dismissing an open's failure) is not
      // a press outside the list.
      if (n instanceof Element && n.closest(".notify-stack")) return;
      onCloseRef.current();
      // The press's own focus change comes after this handler: the button
      // takes the focus back only when the press left it nowhere.
      setTimeout(() => {
        const at = document.activeElement;
        if (at === null || at === document.body) anchor.current?.focus();
      });
    };
    document.addEventListener("mousedown", onDown);
    return () => document.removeEventListener("mousedown", onDown);
  }, [anchor]);

  const onKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    if (e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      close();
      return;
    }
    if (e.key !== "ArrowDown" && e.key !== "ArrowUp") return;
    const items = [
      ...(root.current?.querySelectorAll<HTMLElement>('[role="menuitem"]') ??
        []),
    ];
    if (items.length === 0) return;
    e.preventDefault();
    const i = items.indexOf(document.activeElement as HTMLElement);
    const step = e.key === "ArrowDown" ? 1 : -1;
    items[(i + step + items.length) % items.length].focus();
  };

  const preview = useOpenPreview(sessionId);
  const open = (port: number, to?: string) => {
    void preview.open(port, to).then((opened) => {
      if (!opened) return;
      // Opening a port can change the list (a stray is listed from then on).
      if (port !== 0) targets.refresh();
      close();
    });
  };

  return (
    <div
      ref={root}
      className={`pop down pv-pop ${className}`}
      onKeyDown={onKeyDown}
    >
      <div className="pop-h" aria-hidden="true">
        {t("listLabel")}
      </div>
      {ask && <p className="pv-note">{t("fromPreview")}</p>}
      <div role="menu" aria-label={t("listLabel")}>
        {ask && (
          <button
            type="button"
            className="opt pv-opt"
            role="menuitem"
            onClick={() => open(ask.port, ask.to)}
          >
            <span className="grow t pv-name">
              {t("asked", {
                target: ask.to ?? t("port", { port: String(ask.port) }),
              })}
            </span>
            <span className="pv-act">{t("open")}</span>
          </button>
        )}
        {targets.files.map((f) => (
          <button
            key={`f:${f.path}`}
            type="button"
            className="opt pv-opt"
            role="menuitem"
            onClick={() => open(0, f.path)}
          >
            <span className="grow">
              <span className="t pv-name">{f.label}</span>
              <span className="d mono pv-path">{f.path}</span>
            </span>
            <span className="pv-act">{t("open")}</span>
          </button>
        ))}
        {targets.ports.map((p) => (
          <button
            key={`p:${p.port}`}
            type="button"
            className="opt pv-opt"
            role="menuitem"
            onClick={() => open(p.port)}
          >
            <span className="pv-port mono">
              {t("port", { port: String(p.port) })}
            </span>
            <span className="grow pv-proc mono">{p.process}</span>
            {p.shared && (
              <span className="label-pill pill-cold" title={t("sharedHint")}>
                {t("shared")}
              </span>
            )}
            <span className="pv-act">{t("open")}</span>
          </button>
        ))}
      </div>
      {targets.error ? (
        <div className="pv-empty" role="alert">
          <span>{t("readFailed")}</span>
          <button
            type="button"
            className="btn sm"
            onClick={() => targets.refresh()}
          >
            {t("retry")}
          </button>
        </div>
      ) : (
        targets.ports.length === 0 &&
        targets.files.length === 0 && (
          <p className="pv-empty">{t("nothingRunning")}</p>
        )
      )}
    </div>
  );
}

// PreviewButton is the session header's Preview: shown while previews are on
// and read (muted with nothing to open), polling while the session is shown
// (shown) and its sandbox runs. A lone target opens at once, several from its
// list, each in a new tab: Flow never frames a preview.
export function PreviewButton({
  sessionId,
  sandboxWarm,
  shown = true,
  files,
}: {
  sessionId: string;
  sandboxWarm: boolean;
  shown?: boolean;
  // files: rows above the ports, each landing on its path.
  files?: PreviewFile[];
}) {
  const targets = usePreviewTargets(sessionId, sandboxWarm && shown, files);
  if (!targets) return null;
  return <PreviewMenuButton sessionId={sessionId} targets={targets} />;
}

// PreviewAskNotice puts up the notice that stands in for the header's list
// while it was asked for and the sandbox does not run: which target, and
// why it does not open. It waits for the owner; gone once the sandbox runs
// (the list opens then), on its close, or while the session is not shown
// (shown). The session view renders it once, on every width.
export function PreviewAskNotice({
  sessionId,
  shown = true,
}: {
  sessionId: string;
  shown?: boolean;
}) {
  const { t } = useTranslation("preview");
  const shared = usePreviewSession();
  const notice = shared?.sessionId === sessionId ? shared.notice : null;
  const dismiss = shared?.dismissNotice;
  const target =
    notice?.ask &&
    (notice.ask.to ?? t("port", { port: String(notice.ask.port) }));
  const text =
    notice === null
      ? null
      : target
        ? t("needsSandboxFor", { target })
        : t("needsSandbox");
  useEffect(() => {
    if (text === null || !shown || dismiss === undefined) return;
    const id = `preview-ask:${sessionId}`;
    show(
      id,
      { title: text, body: "", icon: "external" },
      { ms: null, onDismiss: dismiss },
    );
    return () => clear(id);
  }, [text, shown, dismiss, sessionId]);
  return null;
}

// PreviewMenuButton is the Preview chip and its list.
function PreviewMenuButton({
  sessionId,
  targets,
}: {
  sessionId: string;
  targets: PreviewTargets;
}) {
  const { t } = useTranslation("preview");
  const button = useRef<HTMLButtonElement>(null);
  // Under the session's provider the list's state is shared: a card's
  // "+n more" and a signed-out preview page open it.
  const shared = usePreviewSession();
  const ctx = shared?.sessionId === sessionId ? shared : null;
  const [ownOpen, setOwnOpen] = useState(false);
  const open = ctx ? ctx.listOpen : ownOpen;
  const setOpen = (o: boolean) => {
    if (!ctx) setOwnOpen(o);
    else if (o) ctx.openList();
    else ctx.closeList();
  };
  // An open list stays a list: the click closes it.
  const only = useLonePreview(sessionId, targets);
  const lone = open ? null : only;
  const { ports, files, count } = targets;
  // Nothing to open: a faint button, just its name.
  const idle = count === 0;
  const one =
    ports.length === 1 && files.length === 0
      ? t("port", { port: String(ports[0].port) })
      : formatNumber(count);
  return (
    <div className="pv-wrap">
      <button
        ref={button}
        type="button"
        className={
          idle ? "chip chip-btn pv-btn pv-btn-idle" : "chip chip-btn pv-btn"
        }
        title={lone ? lone.hint : t("buttonHint")}
        aria-haspopup={lone ? undefined : "menu"}
        aria-expanded={lone ? undefined : open}
        onClick={lone ? lone.open : () => setOpen(!open)}
      >
        {!idle && <span className="chip-dot pv-dot" aria-hidden="true" />}
        <span className="pv-btn-t">{t("button")}</span>
        {!idle && <span className="mono">{one}</span>}
      </button>
      {open && (
        <PreviewPopup
          sessionId={sessionId}
          targets={targets}
          anchor={button}
          ask={ctx?.ask}
          onClose={() => setOpen(false)}
        />
      )}
    </div>
  );
}
