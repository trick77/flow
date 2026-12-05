import {
  createContext,
  useContext,
  useEffect,
  useRef,
  useState,
  type KeyboardEvent,
} from "react";
import { createPortal } from "react-dom";
import { useTranslation } from "react-i18next";

import { errorCode, fetchAttachment } from "../api";
import type { Attachment } from "../contract/events.gen";
import { Icon } from "../shell/Icon";
import "./attachments.css";

// SandboxWarm: whether the session's sandbox runs now. The images live in the
// sandbox: one that could not be read while it was down is read again once
// it is warm. Without a provider it counts as warm (nothing to wait for).
export const SandboxWarm = createContext(true);

// AttachmentThumbs: a message's images, each a thumbnail that opens large.
// Without a session (the echo of a session not yet created) there is nothing
// to read them from: only their names show.
export function AttachmentThumbs({
  sessionId,
  attachments,
}: {
  sessionId?: string;
  attachments: readonly Attachment[];
}) {
  return (
    <div className="u-atts">
      {attachments.map((a) =>
        sessionId ? (
          // Keyed by session too: another image is a fresh Thumb, its state
          // starts at loading.
          <Thumb
            key={`${sessionId}/${a.id}`}
            sessionId={sessionId}
            attachment={a}
          />
        ) : (
          <NameChip key={a.id} name={a.name} />
        ),
      )}
    </div>
  );
}

function NameChip({ name }: { name: string }) {
  return (
    <span className="u-att-chip" title={name}>
      <Icon name="image" />
      <span className="u-att-name">{name}</span>
    </span>
  );
}

// failed: gone for good (not_found) or for now (the sandbox not reachable).
type Load =
  | { state: "loading" }
  | { state: "ok"; url: string }
  | { state: "failed"; gone: boolean };

// Thumb reads one image's bytes (cookie auth: through an object URL, not an
// <img src> to the API). A failed read leaves the name chip. An image that
// does not exist stays one; any other failure is read once more each time
// the sandbox turns warm, no timer.
function Thumb({
  sessionId,
  attachment,
}: {
  sessionId: string;
  attachment: Attachment;
}) {
  const { t } = useTranslation("timeline");
  const [load, setLoad] = useState<Load>({ state: "loading" });
  const [open, setOpen] = useState(false);
  // Bumped to read again; the effect follows it.
  const [attempt, setAttempt] = useState(0);
  const warm = useContext(SandboxWarm);
  const [seenWarm, setSeenWarm] = useState(warm);
  const btn = useRef<HTMLButtonElement>(null);
  const { id, name } = attachment;

  if (warm !== seenWarm) {
    setSeenWarm(warm);
    if (warm && load.state === "failed" && !load.gone) {
      setLoad({ state: "loading" });
      setAttempt((n) => n + 1);
    }
  }

  useEffect(() => {
    const ctl = new AbortController();
    let url: string | undefined;
    fetchAttachment(sessionId, id, ctl.signal).then(
      (blob) => {
        if (ctl.signal.aborted) return;
        url = URL.createObjectURL(blob);
        setLoad({ state: "ok", url });
      },
      (err: unknown) => {
        if (ctl.signal.aborted) return;
        setLoad({ state: "failed", gone: errorCode(err) === "not_found" });
      },
    );
    return () => {
      ctl.abort();
      if (url) URL.revokeObjectURL(url);
    };
  }, [sessionId, id, attempt]);

  if (load.state === "failed" && load.gone) return <NameChip name={name} />;
  if (load.state === "failed") {
    // Not read for now: a click reads it once more.
    return (
      <button
        type="button"
        className="u-att-chip"
        title={t("attachmentRetry")}
        aria-label={t("attachmentRetryName", { name })}
        onClick={() => {
          setLoad({ state: "loading" });
          setAttempt((n) => n + 1);
        }}
      >
        <Icon name="image" />
        <span className="u-att-name">{name}</span>
      </button>
    );
  }
  if (load.state === "loading") {
    return (
      <span
        className="u-att-ph"
        role="img"
        aria-busy="true"
        aria-label={t("attachmentLoading", { name })}
      />
    );
  }
  return (
    <>
      <button
        ref={btn}
        type="button"
        className="u-att"
        title={name}
        onClick={() => setOpen(true)}
      >
        <img src={load.url} alt={name} />
      </button>
      {open && (
        <ImageViewer
          url={load.url}
          name={name}
          onClose={() => {
            // Back to the thumbnail: a click does not focus a button in
            // every browser.
            btn.current?.focus();
            setOpen(false);
          }}
        />
      )}
    </>
  );
}

// ImageViewer: one image fitted into the viewport, over a scrim. Escape, the
// scrim and the close button close it.
export function ImageViewer({
  url,
  name,
  onClose,
}: {
  url: string;
  name: string;
  onClose: () => void;
}) {
  const { t } = useTranslation("timeline");
  const closeBtn = useRef<HTMLButtonElement>(null);

  useEffect(() => {
    closeBtn.current?.focus();
  }, []);

  // Escape closes it wherever the focus is (a click on the image takes it
  // off the button): heard on the document, first, while it is open.
  const close = useRef(onClose);
  useEffect(() => {
    close.current = onClose;
  });
  useEffect(() => {
    const onEscape = (e: globalThis.KeyboardEvent) => {
      if (e.key !== "Escape") return;
      e.preventDefault();
      e.stopPropagation();
      close.current();
    };
    document.addEventListener("keydown", onEscape, true);
    return () => document.removeEventListener("keydown", onEscape, true);
  }, []);

  const onKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    // The close button is the dialog's only control: Tab stays on it.
    if (e.key === "Tab") {
      e.preventDefault();
      closeBtn.current?.focus();
    }
  };

  return createPortal(
    <div
      className="imgv-scrim"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
    >
      <div
        className="imgv"
        role="dialog"
        aria-modal="true"
        aria-label={name}
        onKeyDown={onKeyDown}
      >
        <img className="imgv-img" src={url} alt={name} />
        <button
          ref={closeBtn}
          type="button"
          className="imgv-close"
          aria-label={t("imageClose")}
          title={t("imageClose")}
          onClick={onClose}
        >
          <Icon name="x" />
        </button>
      </div>
    </div>,
    document.body,
  );
}
