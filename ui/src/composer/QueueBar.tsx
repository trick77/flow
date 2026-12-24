import { Fragment, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { errorCode, removeQueued, sendQueuedNow } from "../api";
import type {
  Attachment,
  MessageOrigin,
  ReportOutcome,
} from "../contract/events.gen";
import { formatClock, formatNumber } from "../i18n/format";
import { clear, showFailure, useOwnedSlots } from "../notify";
import { Icon } from "../shell/Icon";
import { useEscapeClose } from "../shell/useEscapeClose";
import { PdfChip } from "../timeline/Attachments";

// What the bar shows of a queued message (the timeline's QueuedMessage).
export interface Queued {
  messageId: string;
  text: string;
  origin?: MessageOrigin;
  attachments?: Attachment[];
  // Handed into the running turn, not read yet.
  steer?: boolean;
  // Origin child_report: the report this message delivers.
  report?: {
    session: string;
    title?: string;
    outcome: ReportOutcome;
    peer?: boolean;
  };
  // A revision's approved spec sent to the build: shown by its title, sent
  // now but never removed (the server refuses: it would be lost).
  revision?: { title: string; version?: number };
}

// LONG_TOOL_MS: from this age on, a running foreground tool is asked about
// before Interrupt & send kills it (a gate, a build).
const LONG_TOOL_MS = 60_000;

// toolAge: how long a tool started at since has run, NaN without a start.
function toolAge(since?: string): number {
  return since ? Date.now() - Date.parse(since) : NaN;
}

// queueSlot is the notice slot of a queued message's failed action.
const queueSlot = (sessionId: string, messageId: string) =>
  `queue-${sessionId}-${messageId}`;

// QueueBar lists the messages waiting while a turn runs, above the composer,
// as muted bubbles on the user's side: Interrupt & send interrupts the turn
// and sends one at once, × drops it.
// When a foreground tool of the turn has run for LONG_TOOL_MS or more, the
// interrupt is confirmed inline first. A message leaves the bar when the
// stream says it was dequeued; until then its buttons stay disabled after a
// click.
export function QueueBar({
  sessionId,
  queue,
  toolSince,
}: {
  sessionId: string;
  queue: readonly Queued[];
  // The earliest start of a foreground tool the running turn still runs.
  toolSince?: string;
}) {
  const { t } = useTranslation("composer");
  // Messages an action is under way or done for: their buttons stay off
  // until the stream drops them from the queue.
  const [busy, setBusy] = useState<ReadonlySet<string>>(new Set());
  // The message whose interrupt waits for a confirmation, with how long the
  // tool had run when it was asked.
  const [confirming, setConfirming] = useState<{
    messageId: string;
    duration: string;
  } | null>(null);
  const confirmBox = useRef<HTMLDivElement>(null);
  useEscapeClose(
    confirmBox,
    confirming ? () => setConfirming(null) : undefined,
  );
  // The question is moot once the command finished or its message left the
  // queue: drop it.
  if (
    confirming &&
    (toolSince === undefined ||
      !queue.some((q) => q.messageId === confirming.messageId))
  ) {
    setConfirming(null);
  }
  // A queued message's failure goes with the bar, or with the message
  // when it leaves the queue.
  useOwnedSlots(...queue.map((q) => queueSlot(sessionId, q.messageId)));
  if (queue.length === 0) return null;

  const act = (
    messageId: string,
    call: (sessionId: string, messageId: string) => Promise<void>,
  ) => {
    // One notice slot per queued message: another try takes the old
    // failure down.
    const slot = queueSlot(sessionId, messageId);
    clear(slot);
    setBusy((b) => new Set(b).add(messageId));
    call(sessionId, messageId).catch((err: unknown) => {
      setBusy((b) => {
        const next = new Set(b);
        next.delete(messageId);
        return next;
      });
      showFailure(slot, { code: errorCode(err) });
    });
  };

  const sendNow = (messageId: string) => {
    const ran = toolAge(toolSince);
    if (ran >= LONG_TOOL_MS) {
      setConfirming({ messageId, duration: formatClock(ran) });
      return;
    }
    act(messageId, sendQueuedNow);
  };

  return (
    <div className="queue" aria-label={t("queueLabel")} role="group">
      {queue.map((q) => {
        // A report or reply is the host's to deliver: no buttons. Nor has
        // Flow's own line for a plan or question answered late, should one
        // ever wait.
        const report = q.origin === "child_report";
        const hosts =
          report || q.origin === "plan_reply" || q.origin === "question_reply";
        // PDFs show by name, each a chip that downloads; only the images
        // are counted.
        const atts = q.attachments ?? [];
        const images = atts.filter(
          (a) => a.mediaType !== "application/pdf",
        ).length;
        const pdfs = atts.filter((a) => a.mediaType === "application/pdf");
        return (
          <Fragment key={q.messageId}>
            <div className="queued">
              <div className="q-bubble" title={q.text}>
                {report && q.report?.title !== undefined && (
                  <span className="q-from">{q.report.title}</span>
                )}
                {q.origin === "peer_session" && (
                  <span className="q-from">{t("queuedFromPeer")}</span>
                )}
                {q.revision !== undefined && (
                  <span className="q-from">{t("queuedRevision")}</span>
                )}
                <span className="q-txt">
                  {q.revision !== undefined
                    ? q.revision.version !== undefined
                      ? `${q.revision.title}${t("specSeparator", { ns: "common" })}${t("specVersion", { ns: "common", n: q.revision.version })}`
                      : q.revision.title
                    : q.text}
                </span>
              </div>
              <div className="q-meta">
                <span>
                  {!report
                    ? t(q.steer ? "queuedSteer" : "queued")
                    : q.report?.peer
                      ? t("queuedReply")
                      : t("queuedReport")}
                </span>
                {images > 0 && (
                  <>
                    <span aria-hidden="true">·</span>
                    <span>
                      {t("queuedImages", {
                        count: images,
                        n: formatNumber(images),
                      })}
                    </span>
                  </>
                )}
                {pdfs.map((a) => (
                  <PdfChip key={a.id} sessionId={sessionId} attachment={a} />
                ))}
                {!hosts && (
                  <>
                    <button
                      className="q-act"
                      type="button"
                      disabled={busy.has(q.messageId)}
                      onClick={() => sendNow(q.messageId)}
                    >
                      {t("sendNow")}
                    </button>
                    {q.revision === undefined && (
                      <button
                        className="q-act q-x"
                        type="button"
                        aria-label={t("remove")}
                        title={t("remove")}
                        disabled={busy.has(q.messageId)}
                        onClick={() => act(q.messageId, removeQueued)}
                      >
                        <Icon name="x" />
                      </button>
                    )}
                  </>
                )}
              </div>
            </div>
            {toolSince !== undefined &&
              confirming?.messageId === q.messageId && (
                <div
                  ref={confirmBox}
                  className="confirm queue-confirm"
                  role="alertdialog"
                  aria-label={t("interruptConfirmLabel")}
                >
                  {t("interruptRunning", { duration: confirming.duration })}
                  <div className="row-inline">
                    <button
                      type="button"
                      className="btn sm danger"
                      onClick={() => {
                        setConfirming(null);
                        act(q.messageId, sendQueuedNow);
                      }}
                    >
                      {t("interruptAction")}
                    </button>
                    <button
                      type="button"
                      className="btn sm ghost"
                      onClick={() => setConfirming(null)}
                    >
                      {t("cancel")}
                    </button>
                  </div>
                </div>
              )}
          </Fragment>
        );
      })}
    </div>
  );
}
