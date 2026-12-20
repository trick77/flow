import { createContext, useContext, useEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { useTranslation } from "react-i18next";

import { errorCode, fetchAttachment } from "../api";
import type { Attachment } from "../contract/events.gen";
import { Icon } from "../shell/Icon";
import { useModal } from "../shell/useModal";
import "./attachments.css";

// SandboxWarm: whether the session's sandbox runs now. The images live in the
// sandbox: one that could not be read while it was down is read again once
// it is warm. Without a provider it counts as warm (nothing to wait for).
export const SandboxWarm = createContext(true);

// AttachmentThumbs: a message's files, an image as a thumbnail that opens
// large, a PDF as a chip that downloads it. Without a session (the echo of a
// session not yet created) there is nothing to read them from: only their
// names show.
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
        a.mediaType === "application/pdf" ? (
          <PdfChip key={a.id} sessionId={sessionId} attachment={a} />
        ) : sessionId ? (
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

// download hands the bytes over as a file of the attachment's name. The URL
// is revoked long after the click: Firefox and Safari start a blob download
// asynchronously and fail on a URL revoked in the same tick.
function download(blob: Blob, name: string) {
  const url = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = url;
  a.download = name;
  document.body.appendChild(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 40_000);
}

// PdfChip: a PDF named, never shown. A click reads its bytes and downloads
// them under its name; while it reads, a second click does nothing. A read
// that failed for now can be clicked again (the sandbox was unreachable); one
// that failed for good (not_found) is only the name, as is an echo's PDF:
// without a session there is nothing to read from.
export function PdfChip({
  sessionId,
  attachment,
}: {
  sessionId?: string;
  attachment: Attachment;
}) {
  const { t } = useTranslation("timeline");
  const { id, name } = attachment;
  const [state, setState] = useState<"idle" | "busy" | "failed" | "gone">(
    "idle",
  );
  const get = () => {
    if (!sessionId || state === "busy" || state === "gone") return;
    setState("busy");
    fetchAttachment(sessionId, id).then(
      (blob) => {
        download(blob, name);
        setState("idle");
      },
      (err: unknown) => {
        setState(errorCode(err) === "not_found" ? "gone" : "failed");
      },
    );
  };
  if (!sessionId || state === "gone") {
    return (
      <span className="u-att-chip" title={name}>
        <Icon name="file" />
        <span className="u-att-name">{name}</span>
      </span>
    );
  }
  if (state === "failed") {
    return (
      <button
        type="button"
        className="u-att-chip"
        title={t("attachmentRetry")}
        aria-label={t("attachmentRetryName", { name })}
        onClick={get}
      >
        <Icon name="file" />
        <span className="u-att-name">{name}</span>
      </button>
    );
  }
  return (
    <button
      type="button"
      className="u-att-chip"
      title={t("attachmentDownload", { name })}
      aria-label={t("attachmentDownload", { name })}
      aria-busy={state === "busy" || undefined}
      onClick={get}
    >
      <Icon name="file" />
      <span className="u-att-name">{name}</span>
    </button>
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
function ImageViewer({
  url,
  name,
  onClose,
}: {
  url: string;
  name: string;
  onClose: () => void;
}) {
  const { t } = useTranslation("timeline");
  const { dialog, first, onKeyDown, scrim } = useModal(onClose);

  return createPortal(
    <div className="imgv-scrim" {...scrim}>
      <div
        ref={dialog}
        className="imgv"
        tabIndex={-1}
        role="dialog"
        aria-modal="true"
        aria-label={name}
        onKeyDown={onKeyDown}
      >
        <img className="imgv-img" src={url} alt={name} />
        <button
          ref={first}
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
