import { useRef, useState, type FormEvent, type ReactNode } from "react";
import { useTranslation } from "react-i18next";

import { createPreviewTicket, errorCode, openPreview } from "../api";
import type { ErrorCode, Preview } from "../api/types.gen";
import { Icon } from "../shell/Icon";
import { usePreviews } from "./usePreviews";

// FRAME_SANDBOX: the dev server's page runs as on its own origin (scripts,
// its cookie, forms, popups, dialogs, downloads), never on Flow's.
const FRAME_SANDBOX =
  "allow-scripts allow-same-origin allow-forms allow-popups allow-modals allow-downloads";

// parsePort reads a port number typed by the owner: 1 to 65535, digits only.
export function parsePort(text: string): number | null {
  const s = text.trim();
  if (!/^\d{1,5}$/.test(s)) return null;
  const n = Number(s);
  return n >= 1 && n <= 65535 ? n : null;
}

interface Frame {
  port: number;
  url: string;
  // The ticket URL the frame loads; undefined while it is asked for.
  ticket?: string;
  error?: ErrorCode;
  // Counts the loads: a reload is a new frame even for an equal URL.
  n: number;
}

// PreviewPane is the panel's Preview tab: the session's dev-server ports
// (read again while active), one of them in a frame, or in a new browser tab.
// Every load goes through a one-use ticket that signs the browser in to the
// port's own origin. Port numbers are identifiers: shown raw, never grouped.
export function PreviewPane({
  sessionId,
  active,
  sandboxDown,
  renderError,
}: {
  sessionId: string;
  // The tab is shown (and the panel open).
  active: boolean;
  // The sandbox is known not to run: nothing to ask.
  sandboxDown: boolean;
  // renderError shows an error as the panel does (sandbox_unavailable with
  // its Start button).
  renderError: (code: ErrorCode, onRetry: () => void) => ReactNode;
}) {
  const { t } = useTranslation("panel");
  const [frame, setFrame] = useState<Frame | null>(null);
  // The list is read while it is shown, not behind the frame.
  const { state, refresh } = usePreviews(
    sessionId,
    active && !sandboxDown && frame === null,
  );
  // popupBlocked: the browser refused the new tab.
  const [failed, setFailed] = useState<ErrorCode | "popupBlocked" | null>(null);
  const [portText, setPortText] = useState("");
  const [portInvalid, setPortInvalid] = useState(false);
  const [adding, setAdding] = useState(false);
  const ask = useRef(0);

  const loadFrame = (port: number, url: string, n: number) => {
    const mine = ++ask.current;
    setFrame({ port, url, n });
    createPreviewTicket(sessionId, port).then(
      (tk) => {
        if (ask.current === mine) setFrame({ port, url, n, ticket: tk.url });
      },
      (err: unknown) => {
        if (ask.current === mine) {
          setFrame({ port, url, n, error: errorCode(err) });
        }
      },
    );
  };

  // openTab opens the window inside the click (a popup blocker lets only
  // that through) and points it at the ticket once it is there.
  const openTab = (port: number) => {
    setFailed(null);
    const w = window.open("", "_blank");
    // A blocked tab is not retried after the await: the blocker refuses that
    // one too, outside the click.
    if (!w) {
      setFailed("popupBlocked");
      return;
    }
    w.opener = null;
    createPreviewTicket(sessionId, port).then(
      (tk) => {
        w.location.href = tk.url;
      },
      (err: unknown) => {
        w.close();
        setFailed(errorCode(err));
      },
    );
  };

  const addPort = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault();
    const port = parsePort(portText);
    setFailed(null);
    if (port === null) {
      setPortInvalid(true);
      return;
    }
    setPortInvalid(false);
    setAdding(true);
    openPreview(sessionId, port).then(
      () => {
        setAdding(false);
        setPortText("");
        refresh();
      },
      (err: unknown) => {
        setAdding(false);
        setFailed(errorCode(err));
      },
    );
  };

  const failure = failed && (
    <p className="rp-err pv-msg" role="alert">
      {t("openFailed")}{" "}
      {failed === "popupBlocked"
        ? t("popupBlocked")
        : t(failed, { ns: "errors" })}
    </p>
  );

  if (frame) {
    return (
      <>
        <div className="urlbar">
          <button
            type="button"
            className="icon-btn"
            aria-label={t("backToList")}
            title={t("backToList")}
            onClick={() => {
              ask.current++;
              setFrame(null);
              setFailed(null);
            }}
          >
            <Icon name="back" />
          </button>
          <Icon name="lock" />
          <span className="u" title={frame.url} aria-label={t("previewUrl")}>
            {frame.url}
          </span>
          <button
            type="button"
            className="icon-btn"
            aria-label={t("reloadPreview")}
            title={t("reloadPreview")}
            onClick={() => loadFrame(frame.port, frame.url, frame.n + 1)}
          >
            <Icon name="reload" />
          </button>
          <button
            type="button"
            className="icon-btn"
            aria-label={t("openNewTab")}
            title={t("openNewTab")}
            onClick={() => openTab(frame.port)}
          >
            <Icon name="external" />
          </button>
        </div>
        {failure}
        {frame.error ? (
          <div className="rp-empty" role="alert">
            <p>
              {t("openFailed")} {t(frame.error, { ns: "errors" })}
            </p>
            <button
              type="button"
              className="btn sm"
              onClick={() => loadFrame(frame.port, frame.url, frame.n + 1)}
            >
              {t("retry")}
            </button>
          </div>
        ) : frame.ticket ? (
          <iframe
            key={frame.n}
            className="pv-frame"
            title={t("frameLabel", { port: String(frame.port) })}
            sandbox={FRAME_SANDBOX}
            src={frame.ticket}
          />
        ) : (
          <p className="rp-empty" role="status">
            {t("frameLoading")}
          </p>
        )}
      </>
    );
  }

  if (sandboxDown) return renderError("sandbox_unavailable", refresh);
  if (state.kind === "off") {
    return <p className="rp-empty">{t("previewOff")}</p>;
  }
  if (state.kind === "error") return renderError(state.code, refresh);
  if (state.kind === "loading") {
    return (
      <p className="rp-empty" role="status">
        {t("previewLoading")}
      </p>
    );
  }

  return (
    <div className="pv-scroll">
      {state.items.length === 0 ? (
        <p className="rp-empty">{t("previewEmpty")}</p>
      ) : (
        <ul className="pv-list" aria-label={t("portsLabel")}>
          {state.items.map((p) => (
            <PortRow
              key={p.port}
              preview={p}
              onOpen={() => {
                setFailed(null);
                loadFrame(p.port, p.url, 0);
              }}
              onOpenTab={() => openTab(p.port)}
            />
          ))}
        </ul>
      )}
      <form className="pv-add" onSubmit={addPort} noValidate>
        <input
          className="pv-input mono"
          type="text"
          inputMode="numeric"
          autoComplete="off"
          aria-label={t("portField")}
          placeholder={t("portPlaceholder")}
          aria-invalid={portInvalid}
          aria-describedby={portInvalid ? "pv-port-err" : undefined}
          value={portText}
          onChange={(e) => {
            setPortText(e.target.value);
            setPortInvalid(false);
          }}
        />
        <button type="submit" className="btn sm" disabled={adding}>
          {t("openByNumber")}
        </button>
      </form>
      {portInvalid && (
        <p className="rp-err pv-msg" id="pv-port-err" role="alert">
          {t("portInvalid")}
        </p>
      )}
      {failure}
    </div>
  );
}

function PortRow({
  preview: p,
  onOpen,
  onOpenTab,
}: {
  preview: Preview;
  onOpen: () => void;
  onOpenTab: () => void;
}) {
  const { t } = useTranslation("panel");
  const port = String(p.port);
  return (
    <li className="pv-row">
      <span className="pv-port mono">{port}</span>
      {p.process && <span className="pv-proc mono">{p.process}</span>}
      {p.shared && (
        <span className="label-pill pill-cold" title={t("sharedHint")}>
          {t("shared")}
        </span>
      )}
      {p.listening === false && (
        <span className="pv-silent">{t("notListening")}</span>
      )}
      <span className="hdr-spacer" />
      <button
        type="button"
        className="btn sm"
        aria-label={t("openPort", { port })}
        onClick={onOpen}
      >
        {t("open")}
      </button>
      <button
        type="button"
        className="icon-btn"
        aria-label={t("openPortNewTab", { port })}
        title={t("openNewTab")}
        onClick={onOpenTab}
      >
        <Icon name="external" />
      </button>
    </li>
  );
}
