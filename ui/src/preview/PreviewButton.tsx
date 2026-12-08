import {
  useEffect,
  useRef,
  useState,
  type FormEvent,
  type KeyboardEvent,
  type RefObject,
} from "react";
import { useTranslation } from "react-i18next";

import { createPreviewTicket, openPreview as addPort } from "../api";
import { readPreviewLog } from "../api/client";
import type { ErrorCode, Preview } from "../api/types.gen";
import { formatNumber } from "../i18n/format";
import { clear, show } from "../notify";
import {
  openInTab,
  openPreview,
  parsePort,
  type OpenResult,
} from "./openPreview";
import { usePreviewSession, type PreviewAsk } from "./PreviewContext";
import { PreviewRequests } from "./PreviewRequests";
import { usePreviews } from "./usePreviews";
import "./preview.css";

// PreviewFile is a file of the session a preview can land on (to).
export interface PreviewFile {
  label: string;
  path: string;
}

// PreviewTargets is what can be opened: the session's ports (a port opened
// by hand that does not listen yet too) and the files; count: the listening
// ports and the files. error: the ports could not be read.
export interface PreviewTargets {
  ports: Preview[];
  files: PreviewFile[];
  count: number;
  error?: ErrorCode;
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
  const count = ports.filter((p) => p.listening).length + files.length;
  return { ports, files, count, refresh };
}

// useColdRequests says whether the session's preview log holds a request,
// read once while enabled (the sandbox does not run and the session is
// shown) and again on another session or a new enable; no polling. The log
// is Flow's: reading it never starts the sandbox. Any error (previews off
// among them) answers false.
export function useColdRequests(sessionId: string, enabled: boolean): boolean {
  const [read, setRead] = useState<{ sessionId: string; any: boolean } | null>(
    null,
  );
  // A new enable forgets the last answer: the read below gives the next.
  const [wasEnabled, setWasEnabled] = useState(enabled);
  if (enabled !== wasEnabled) {
    setWasEnabled(enabled);
    setRead(null);
  }
  useEffect(() => {
    if (!enabled) return;
    let live = true;
    readPreviewLog(sessionId, 0, 1, false).then(
      (log) => {
        if (live) setRead({ sessionId, any: log.items.length > 0 });
      },
      () => {
        if (live) setRead({ sessionId, any: false });
      },
    );
    return () => {
      live = false;
    };
  }, [sessionId, enabled]);
  return enabled && read?.sessionId === sessionId && read.any;
}

// PreviewPopup is the list of targets under its button (anchor): a row per
// file and port opens it in a new tab, the port field opens a port by
// number. Up and Down move between the rows; Escape, a click outside and an
// opened tab close it, the focus goes back to the anchor. Without targets
// (the sandbox does not run) it holds just the Requests row.
export function PreviewPopup({
  sessionId,
  targets,
  anchor,
  onClose,
  className = "",
  ask = null,
}: {
  sessionId: string;
  targets: PreviewTargets | null;
  anchor: RefObject<HTMLButtonElement | null>;
  onClose: () => void;
  className?: string;
  // ask: the target a signed-out preview page asked for, the first row.
  ask?: PreviewAsk | null;
}) {
  const { t } = useTranslation("preview");
  const root = useRef<HTMLDivElement>(null);
  // invalid: the port field holds no port; said below the field until it
  // changes.
  const [invalid, setInvalid] = useState(false);
  const [portText, setPortText] = useState("");
  const [busy, setBusy] = useState(false);
  // The Requests dialog: under the session's provider it is the provider's
  // (it outlives this list and its button) and the list just closes.
  // Without one (a lone button) it stands in for the list, which its owner
  // keeps mounted while it is open; closing it closes the list.
  const shared = usePreviewSession();
  const ctx = shared?.sessionId === sessionId ? shared : null;
  const [requests, setRequests] = useState(false);
  const requestsRef = useRef(false);
  useEffect(() => {
    requestsRef.current = requests;
  });

  const close = () => {
    onClose();
    anchor.current?.focus();
  };
  const showRequests = () => {
    if (!ctx) {
      setRequests(true);
      return;
    }
    ctx.openRequests();
    close();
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
      if (requestsRef.current) return;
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
    if (e.target instanceof HTMLInputElement) return;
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

  // One notice slot for the session's opens: another open takes the old
  // failure down.
  const slot = `preview-open-${sessionId}`;
  const fail = (body: string) =>
    show(slot, {
      title: t("actionFailed", { ns: "notify" }),
      body,
      icon: "alert",
      error: true,
    });
  // done takes an open's result: the opened tab ends the list.
  const done = (r: OpenResult) => {
    if (r === "opened") close();
    else
      fail(
        r === "blocked"
          ? t("popupBlocked")
          : `${t("openFailed")} ${t(r, { ns: "errors" })}`,
      );
  };
  const open = (port: number, to?: string) => {
    clear(slot);
    setInvalid(false);
    void openPreview(sessionId, port, to).then((r) => {
      // Opening a port can change the list (a stray is listed from then on).
      if (r === "opened" && port !== 0) targets?.refresh();
      done(r);
    });
  };

  // openByNumber opens the tab inside the submit, then makes the port the
  // session's and asks for its ticket.
  const openByNumber = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault();
    clear(slot);
    const port = parsePort(portText);
    if (port === null) {
      setInvalid(true);
      return;
    }
    setInvalid(false);
    setBusy(true);
    void openInTab(() =>
      addPort(sessionId, port).then(() => createPreviewTicket(sessionId, port)),
    ).then((r) => {
      setBusy(false);
      if (r === "opened") {
        setPortText("");
        targets?.refresh();
      }
      done(r);
    });
  };

  if (requests) {
    return <PreviewRequests sessionId={sessionId} onClose={close} />;
  }
  const requestsMenu = (
    <div role="menu" aria-label={t("requestsTitle")}>
      <button
        type="button"
        className="opt pv-opt"
        role="menuitem"
        onClick={showRequests}
      >
        <span className="grow t pv-name">{t("requests")}</span>
        <span className="pv-act">{t("requestsShow")}</span>
      </button>
    </div>
  );
  if (!targets) {
    return (
      <div
        ref={root}
        className={`pop down pv-pop ${className}`}
        onKeyDown={onKeyDown}
      >
        <p className="pv-note">{t("sandboxDown")}</p>
        {requestsMenu}
      </div>
    );
  }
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
            {!p.listening && (
              <span className="pv-idle">{t("notListening")}</span>
            )}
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
      <div className="pop-sep" role="separator" />
      {/* Not a target to open: its own group under the list. Up and Down
          still reach it, they walk every row of the popup. */}
      {requestsMenu}
      <div className="pop-sep" role="separator" />
      <form className="pv-add" onSubmit={openByNumber} noValidate>
        <input
          className="pv-input mono"
          type="text"
          inputMode="numeric"
          autoComplete="off"
          aria-label={t("portField")}
          placeholder={t("portPlaceholder")}
          aria-invalid={invalid}
          aria-describedby={invalid ? "pv-err" : undefined}
          value={portText}
          onChange={(e) => {
            setPortText(e.target.value);
            setInvalid(false);
          }}
        />
        <button type="submit" className="btn sm" disabled={busy}>
          {t("openPort")}
        </button>
      </form>
      {invalid && (
        <p className="pv-err" id="pv-err" role="alert">
          {t("portInvalid")}
        </p>
      )}
    </div>
  );
}

// PreviewButton is the session header's Preview: shown while previews are on
// and read (muted with nothing to open), polling while the session is shown
// (shown) and its sandbox runs. Its list opens each target in a new tab: Flow
// never frames a preview. While the sandbox does not run it stays, muted,
// as long as the session's preview log holds requests: its list then holds
// just Requests (the sandbox's 503 pages among them).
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
  const cold = useColdRequests(sessionId, !sandboxWarm && shown);
  if (targets) {
    return (
      <PreviewMenuButton key="warm" sessionId={sessionId} targets={targets} />
    );
  }
  if (!cold) return null;
  return <PreviewMenuButton key="cold" sessionId={sessionId} targets={null} />;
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

// PreviewMenuButton is the Preview chip and its list; without targets (the
// sandbox does not run) a muted chip whose list holds just Requests.
function PreviewMenuButton({
  sessionId,
  targets,
}: {
  sessionId: string;
  targets: PreviewTargets | null;
}) {
  const { t } = useTranslation("preview");
  const button = useRef<HTMLButtonElement>(null);
  // Under the session's provider the list's state is shared: a card's
  // "+n more" and a signed-out preview page open it. Not the Requests-only
  // list: the provider's would wait for the sandbox.
  const shared = usePreviewSession();
  const ctx = shared?.sessionId === sessionId && targets ? shared : null;
  const [ownOpen, setOwnOpen] = useState(false);
  const open = ctx ? ctx.listOpen : ownOpen;
  const setOpen = (o: boolean) => {
    if (!ctx) setOwnOpen(o);
    else if (o) ctx.openList();
    else ctx.closeList();
  };
  const listening = targets?.ports.filter((p) => p.listening) ?? [];
  const count = targets?.count ?? 0;
  // Nothing to open: a muted button, just its name.
  const idle = count === 0;
  const one =
    listening.length === 1 && targets?.files.length === 0
      ? t("port", { port: String(listening[0].port) })
      : formatNumber(count);
  return (
    <div className="pv-wrap">
      <button
        ref={button}
        type="button"
        className={
          idle ? "chip chip-btn pv-btn pv-btn-idle" : "chip chip-btn pv-btn"
        }
        title={targets ? t("buttonHint") : t("sandboxDown")}
        aria-haspopup="menu"
        aria-expanded={open}
        onClick={() => setOpen(!open)}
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
