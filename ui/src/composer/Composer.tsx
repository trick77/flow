import {
  useCallback,
  useEffect,
  useId,
  useImperativeHandle,
  useLayoutEffect,
  useRef,
  useState,
  type FormEvent,
  type KeyboardEvent,
  type Ref,
} from "react";
import { Trans, useTranslation } from "react-i18next";

import { errorCode, interruptTurn, replyQuestion, sendMessage } from "../api";
import type {
  AgentCatalog,
  Attachment,
  Effort,
  ErrorCode,
  PermissionMode,
  Provider,
  SessionRole,
} from "../api/types.gen";
import type { ContextUsage, TurnOrigin } from "../contract/events.gen";
import { clear, show, useOwnedSlots } from "../notify";
import { Icon } from "../shell/Icon";
import type { BackgroundTask, Compaction } from "../timeline/fold";
import { SessionLink } from "../timeline/SessionLink";
import { DropOverlay, useAttachDrop, useAttachPicker } from "./attachInput";
import { AttachmentStrip } from "./AttachmentStrip";
import { uploadAll, useAttachments, type FailedDraft } from "./attachments";
import { BackgroundChip } from "./BackgroundChip";
import "./composer.css";
import { ComposerActions } from "./ComposerActions";
import { ContextButton } from "./ContextButton";
import { QueueBar, type Queued } from "./QueueBar";
import { capabilitiesOf, toggledMode } from "./catalog";
import { modeKeys } from "./modes";
import {
  SessionPickers,
  settingsBusy,
  useSessionSettings,
  type SettingsPatch,
} from "./SessionPickers";
import { UsageButton } from "./UsageButton";
import { useTurnEnded, type UsageTurn } from "./usagePopup";

const noTasks: readonly BackgroundTask[] = [];

// SendOutcome is how a message's POST ended: returned, its text is back in
// the box of the composer that sent it.
export type SendOutcome =
  { ok: true } | { ok: false; error: ErrorCode; returned: boolean };

// Composer: the message box of a session. Enter sends, Shift+Enter breaks
// the line. While a turn runs a message queues (the server decides) and a
// stop button interrupts the turn; the queue shows above the box. With an
// agent that can (capability steer) a plain message goes into the running
// turn instead; Alt+Enter or the button next to send queues it. While the
// agent waits on a question, the message answers it instead (the reply's
// text, docs/events.md "question with options, Answer in the composer").
// A "!" typed first switches to bash mode, as in the Claude Code CLI: the
// text runs as a shell command in the sandbox instead of going to the agent;
// Esc or Backspace on an empty box leaves it, and so does a sent command.
// Images dropped, pasted or picked go with the next message (not with a
// shell command or an answer): uploaded on send, then referenced by it.
// A session that works in another's worktrees (worksIn) takes only answers:
// without a question a note stands in the box's place.
// initialDraft is the first message of a session just started with images
// that the app could not send: it shows in the box, its error in a notice.
export function Composer({
  sessionId,
  worksIn,
  caughtUp = true,
  running,
  background = false,
  provider,
  role,
  composition,
  model,
  effort,
  mode,
  modeCap,
  catalog,
  queue = [],
  toolSince,
  questionId,
  waiting = false,
  shellRunning = false,
  context,
  compactions,
  compactedNow,
  backgroundTasks = noTasks,
  turnOpen = false,
  turnOrigin,
  usageTurn,
  inputRef,
  onUpdated,
  onSend,
  failedSend,
  onFailedTaken,
  initialDraft,
  onDraftTaken,
  firstPending = false,
}: {
  sessionId: string;
  // The session whose worktrees this one works in: its work comes from
  // there, so the owner's text does not go here, only answers do.
  worksIn?: string;
  // The session's log is read back: whether a question waits is known. Until
  // then a session with worksIn shows neither the note nor the box.
  caughtUp?: boolean;
  running: boolean;
  // No turn runs, a background task still does: stop ends it. A message
  // sent meanwhile is sent, not queued.
  background?: boolean;
  // The session's agent, model, effort and permission mode: pickers in the
  // row under the box.
  provider?: Provider;
  // An orchestrator's model and effort are fixed by its role.
  role?: SessionRole;
  // An orchestrator's composition id, naming its fixed model.
  composition?: string;
  model?: string;
  effort?: Effort;
  mode?: PermissionMode;
  modeCap?: PermissionMode;
  catalog?: AgentCatalog;
  queue?: readonly Queued[];
  // The earliest start of a foreground tool the running turn still runs.
  toolSince?: string;
  // The request id of the question waiting for an answer, if any.
  questionId?: string;
  // The turn waits for the owner (a permission, a question, a plan): a
  // message sent now queues.
  waiting?: boolean;
  // A command the owner ran in bash mode still runs: stop kills it.
  shellRunning?: boolean;
  // The session's context window, shown as a ring: the last of the bar's left
  // group, after the "+" and the cost icon.
  context?: ContextUsage;
  // The main conversation's compactions, for the context popover.
  compactions?: readonly Compaction[];
  // The one of them that context still comes from.
  compactedNow?: Compaction;
  // The session's running background tasks and the open turn's foreground
  // subagent calls: a chip before stop and send lists them. turnOpen: a turn
  // of the session is open, turnOrigin who started it (OpenCode ignores a
  // task's stop during the owner's turn).
  backgroundTasks?: readonly BackgroundTask[];
  turnOpen?: boolean;
  turnOrigin?: TurnOrigin;
  // The log's open turn, whatever the sandbox does: its end renews the cost
  // and the context popover. Absent: turnOpen.
  usageTurn?: UsageTurn;
  inputRef?: Ref<HTMLTextAreaElement>;
  // A model, effort or mode change the server accepted.
  onUpdated?: (fields: SettingsPatch) => void;
  // A plain message is sent: its client id (the id of its message.user or
  // message.queued), its text, when it was sent, and how its POST ended.
  // true: the parent shows it at once, so the box empties now; else the
  // text stays in the locked box until the answer. Not for an answer to a
  // question, a shell command or a message with images.
  onSend?: (
    echo: { messageId: string; text: string; ts: string },
    outcome: Promise<SendOutcome>,
  ) => boolean;
  // A message of this session whose send failed after the composer that
  // sent it was gone. Taken (text into the box, its error in a notice, then
  // onFailedTaken) only into an empty, idle box in plain mode; until then
  // it waits.
  failedSend?: { messageId: string; text: string; error: ErrorCode };
  onFailedTaken?: (messageId: string) => void;
  // A first message whose upload or send failed, to load into the box;
  // onDraftTaken is told once it is loaded, so it is loaded only once.
  initialDraft?: FailedDraft;
  onDraftTaken?: () => void;
  // The first message is still being sent by the app: nothing is taken
  // meanwhile, a follow-up would start the first turn before it.
  firstPending?: boolean;
}) {
  const { t } = useTranslation("composer");
  const inputId = useId();
  const turn = usageTurn ?? { open: turnOpen };
  const ended = useTurnEnded(turn);
  const [text, setText] = useState("");
  const [sending, setSending] = useState(false);
  const [stopping, setStopping] = useState(false);
  // One notice slot per action: a new attempt takes its old failure down.
  const sendSlot = `composer-send-${sessionId}`;
  const stopSlot = `composer-stop-${sessionId}`;
  const settingsSlot = `composer-settings-${sessionId}`;
  // tell puts a failure up as the action's notice; fail with the code's
  // sentence.
  const tell = (slot: string, body: string) =>
    show(slot, {
      title: t("actionFailed", { ns: "notify" }),
      body,
      icon: "alert",
      error: true,
    });
  const fail = (slot: string, code: ErrorCode) =>
    tell(slot, t(code, { ns: "errors" }));
  // One client id per draft: a retry after a lost answer reuses it, so the
  // server acknowledges it as a duplicate instead of sending the message twice.
  // It is renewed after a send succeeds and whenever the text changes.
  const draftId = useRef<string | null>(null);
  // Whether the draft id was made for a shell command: a draft sent in the
  // other mode is another request, never a duplicate of it.
  const draftShell = useRef(false);
  const settings = useSessionSettings(sessionId, onUpdated, (code) => {
    if (code === null) clear(settingsSlot);
    else
      tell(settingsSlot, `${t("settingsFailed")} ${t(code, { ns: "errors" })}`);
  });
  const [bashOn, setBashOn] = useState(false);
  const answersOnly = worksIn !== undefined && worksIn !== "";
  const locked = answersOnly && (!questionId || !caughtUp);
  const noteShown = answersOnly && !questionId && caughtUp;
  // A waiting question ends bash mode: the answer is never a shell command,
  // and after it the composer sends messages again. A session that works in
  // another's worktrees has none.
  if ((questionId || worksIn) && bashOn) setBashOn(false);
  const bash = bashOn && !questionId && !worksIn;
  // An answer left unsent goes with its question, or it would show up as the
  // answer to the next one, which can follow without a render in between.
  const [lastQuestion, setLastQuestion] = useState(questionId);
  if (questionId !== lastQuestion) {
    setLastQuestion(questionId);
    if (answersOnly) setText("");
  }
  // The box going away with the focus in it (its question resolved) hands
  // the focus to the note's link. Its ref's cleanup runs before the DOM
  // removes it: the last moment it can be the active element.
  const box = useRef<HTMLTextAreaElement>(null);
  const boxHadFocus = useRef(false);
  const note = useRef<HTMLParagraphElement>(null);
  const setBox = useCallback((el: HTMLTextAreaElement) => {
    box.current = el;
    boxHadFocus.current = false;
    return () => {
      boxHadFocus.current = document.activeElement === el;
      box.current = null;
    };
  }, []);
  useImperativeHandle(inputRef, () => box.current as HTMLTextAreaElement);
  useLayoutEffect(() => {
    if (!noteShown || !boxHadFocus.current) return;
    boxHadFocus.current = false;
    note.current?.querySelector("a")?.focus();
  }, [noteShown]);
  // The composer is mounted: a send's failure can put its text back here.
  const alive = useRef(false);
  useEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
    };
  }, []);
  // A failed send taken into the box; the parent hears of it once. A first
  // message still being sent, or failed and not loaded yet, goes first: it
  // takes the box, the failed send waits for it to be empty again.
  const [taken, setTaken] = useState<{
    messageId: string;
    error?: ErrorCode;
  } | null>(null);
  const told = useRef<object | null>(null);
  if (
    failedSend &&
    failedSend.messageId !== taken?.messageId &&
    text === "" &&
    !sending &&
    !firstPending &&
    !initialDraft &&
    !bashOn &&
    !questionId &&
    !worksIn
  ) {
    setTaken({ messageId: failedSend.messageId, error: failedSend.error });
    setText(failedSend.text);
  }
  useEffect(() => {
    if (taken === null || told.current === taken) return;
    told.current = taken;
    if (taken.error !== undefined) fail(sendSlot, taken.error);
    // A retry of the same text is the same message.
    draftId.current = taken.messageId;
    draftShell.current = false;
    onFailedTaken?.(taken.messageId);
  });
  // Stop ends only the owner's commands in bash mode. Outside it stop goes
  // to the turn, else to background tasks, and to the commands only with
  // neither; a turn's or background stop leaves the commands running.
  const shellStop = shellRunning && (bash || (!running && !background));

  // A changed draft is another message: a fresh client id, and fresh ids
  // for its images, which a sent or queued message may already hold (its
  // removal from the queue deletes its files by id). Ids never sent with
  // a client id are left alone.
  const renewDraft = () => {
    if (draftId.current === null) return;
    draftId.current = null;
    attach.renewIds();
  };

  const switchBash = (on: boolean) => {
    renewDraft();
    setBashOn(on);
  };

  const edit = (value: string) => {
    renewDraft();
    // A "!" typed or pasted first into an empty box switches to bash mode
    // and is not kept.
    if (
      !bash &&
      !questionId &&
      !worksIn &&
      text === "" &&
      value.startsWith("!")
    ) {
      switchBash(true);
      value = value.slice(1);
    }
    setText(value);
  };

  // Images go only with a message: a shell command or an answer carries
  // none. Images attached before a switch stay, but block the send.
  const attach = useAttachments();
  // A rejected image is told once, in a notice; the same one again is told
  // again. Another set of images takes it down.
  const attachSlot = `composer-attach-${sessionId}`;
  const attachError = attach.error;
  const dismissAttachError = attach.dismissError;
  useEffect(() => {
    if (attachError === null) return;
    show(attachSlot, {
      title: t("actionFailed", { ns: "notify" }),
      body: t(attachError),
      icon: "alert",
      error: true,
    });
    dismissAttachError();
  }, [attachError, attachSlot, dismissAttachError, t]);
  // The session's failures go with its composer (another session, or none).
  useOwnedSlots(sendSlot, stopSlot, settingsSlot, attachSlot);
  const attachOn = !bash && !questionId && !worksIn;
  const stranded = attach.items.length > 0 && !attachOn;
  // busy: a send runs, or the first message is still being sent.
  const busy = sending || firstPending;
  const canAttach = attachOn && !busy;

  // Another set of images is another message.
  const addFiles = (files: File[]) => {
    if (!canAttach || files.length === 0) return;
    clear(attachSlot);
    renewDraft();
    void attach.add(files);
  };
  const removeFile = (id: string) => {
    renewDraft();
    clear(attachSlot);
    attach.remove(id);
  };

  // A message goes into the running turn, unless it is sent to the queue.
  // Not into one that waits for the owner or that the agent began itself:
  // the host queues it there.
  const steers =
    running &&
    !locked &&
    !waiting &&
    turnOrigin !== "provider" &&
    !bash &&
    !questionId &&
    attach.items.length === 0 &&
    capabilitiesOf(catalog, provider)?.steer === true;

  const send = (toQueue = false) => {
    if (locked) return;
    const body = text.trim();
    if (body === "" || busy || attach.busy || stranded) return;
    clear(sendSlot);
    setSending(true);
    const shell = bash;
    if (draftShell.current !== shell) draftId.current = null;
    draftShell.current = shell;
    const items = attach.items;
    // A plain message the parent shows at once (onSend) leaves the box before
    // the server answers, which can take seconds while the session's host
    // starts. The box stays locked until then: a second send would reuse the
    // draft id, which the server drops as a duplicate. A failure puts the
    // text back with the same id, so a retry is acknowledged as a duplicate;
    // after a switch to another session there is no box: the parent keeps
    // it for the session's next composer (returned: false). A message with
    // images stays in the locked box while they upload, as below.
    if (!questionId && !shell && items.length === 0) {
      setTaken(null);
      const messageId = (draftId.current ??= crypto.randomUUID());
      const draft = text;
      const outcome = sendMessage(sessionId, {
        clientId: messageId,
        text: body,
        ...(steers ? { whenBusy: toQueue ? "queue" : "steer" } : {}),
      }).then(
        (): SendOutcome => {
          draftId.current = null;
          setText("");
          return { ok: true };
        },
        (err: unknown): SendOutcome => {
          const error = errorCode(err);
          if (alive.current) {
            setText(draft);
            fail(sendSlot, error);
          }
          return { ok: false, error, returned: alive.current };
        },
      );
      const ts = new Date().toISOString();
      if (onSend?.({ messageId, text: body, ts }, outcome)) setText("");
      void outcome.finally(() => setSending(false));
      return;
    }
    // An answer to the waiting question goes to it, never as a message too.
    // On a refusal (already answered, expired) the draft stays for sending.
    let call: Promise<unknown>;
    if (questionId) {
      call = replyQuestion(sessionId, questionId, { text: body });
    } else {
      const clientId = (draftId.current ??= crypto.randomUUID());
      const post = (attachments?: Attachment[]) =>
        sendMessage(sessionId, {
          clientId,
          text: body,
          ...(shell ? { shell: true } : {}),
          ...(attachments ? { attachments } : {}),
        });
      // The images first, one after another; a failure keeps them all for
      // a retry, which stores them again under the same ids.
      call =
        items.length === 0 ? post() : uploadAll(sessionId, items).then(post);
    }
    call
      .then(() => {
        edit("");
        if (items.length > 0) {
          attach.clear();
          clear(attachSlot);
        }
        // A command sent leaves bash mode, as in the CLI.
        if (shell) switchBash(false);
      })
      .catch((err: unknown) => fail(sendSlot, errorCode(err)))
      .finally(() => setSending(false));
  };

  const drop = useAttachDrop(canAttach, addFiles);
  const attachPicker = useAttachPicker(addFiles);

  // A first message that failed is loaded once per draft, at mount or when
  // it arrives later, however often the effect runs (StrictMode): from then
  // on it is an ordinary draft, sent by hand under its client id.
  const loaded = useRef<FailedDraft | null>(null);
  const load = (d: FailedDraft) => {
    draftId.current = d.clientId;
    draftShell.current = false;
    setBashOn(false);
    setText(d.text);
    attach.reset(d.items);
    clear(attachSlot);
    fail(sendSlot, d.error);
  };
  useEffect(() => {
    if (!initialDraft || loaded.current === initialDraft) return;
    loaded.current = initialDraft;
    load(initialDraft);
    onDraftTaken?.();
  });

  const stop = () => {
    clear(stopSlot);
    setStopping(true);
    interruptTurn(
      sessionId,
      shellStop ? { shells: true } : { background: !running && background },
    )
      .catch((err: unknown) => fail(stopSlot, errorCode(err)))
      .finally(() => setStopping(false));
  };

  const onSubmit = (e: FormEvent) => {
    e.preventDefault();
    send();
  };

  const onKeyDown = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.nativeEvent.isComposing) return;
    if (e.key === "Enter" && !e.shiftKey) {
      e.preventDefault();
      send(e.altKey);
      return;
    }
    if (
      e.key === "Tab" &&
      e.shiftKey &&
      !e.ctrlKey &&
      !e.altKey &&
      !e.metaKey
    ) {
      // As in the Claude Code CLI: plan and auto back and forth. Nothing to
      // switch to, the focus moves back as usual. A second press while the
      // first switch is under way is dropped, never the focus moved.
      const next =
        provider && model && mode && mode in modeKeys && catalog
          ? toggledMode(settings.pending.mode ?? mode, catalog.modes, modeCap)
          : undefined;
      if (next) {
        e.preventDefault();
        if (!settingsBusy(settings.pending)) settings.change({ mode: next });
      }
      return;
    }
    if (
      bash &&
      (e.key === "Escape" || (e.key === "Backspace" && text === ""))
    ) {
      e.preventDefault();
      switchBash(false);
    }
  };

  // In bash mode the turn's queue and interrupt stay out of sight; stop is
  // there for a command that still runs.
  const canStop = bash ? shellRunning : running || background || shellRunning;
  const stopName = shellStop
    ? t("stopShell")
    : running
      ? t("stop")
      : t("stopBackground");
  const placeholder = questionId
    ? t("answerPlaceholder")
    : bash
      ? t("bashPlaceholder")
      : t("placeholder");
  const sendName = questionId
    ? t("answer")
    : bash
      ? t("runShell")
      : running
        ? t(steers ? "steer" : "queue")
        : t("send");
  const cantSend = busy || attach.busy || stranded || text.trim() === "";
  return (
    <div className="dock-in">
      {!bash && (
        <QueueBar
          sessionId={sessionId}
          queue={queue}
          toolSince={toolSince}
          locked={Boolean(worksIn)}
        />
      )}
      <form
        className={bash ? "composer bash" : "composer"}
        onSubmit={onSubmit}
        {...drop.dropHandlers}
      >
        {bash && (
          <span className="bash-chip" aria-hidden="true">
            !
          </span>
        )}
        {noteShown && (
          <p className="comp-note" role="status" ref={note}>
            <Trans
              t={t}
              i18nKey="worksInLocked"
              components={{
                owner: <SessionLink id={worksIn}>{null}</SessionLink>,
              }}
            />
          </p>
        )}
        {!locked && (
          <>
            <label className="sr" htmlFor={inputId}>
              {placeholder}
            </label>
            <textarea
              id={inputId}
              ref={setBox}
              rows={2}
              placeholder={placeholder}
              value={text}
              readOnly={busy}
              aria-busy={busy}
              onChange={(e) => edit(e.target.value)}
              onKeyDown={onKeyDown}
              onPaste={drop.onPaste}
            />
          </>
        )}
        {!locked && attach.items.length > 0 && (
          <AttachmentStrip
            items={attach.items}
            disabled={busy}
            onRemove={removeFile}
          />
        )}
        {drop.dragging && <DropOverlay />}
        <div className="comp-bar">
          {!worksIn && attachPicker.input}
          <div className="comp-tools">
            <ComposerActions
              disabled={busy}
              actions={
                attachOn
                  ? [
                      {
                        key: "attach",
                        icon: "image",
                        label: t("attach"),
                        onSelect: attachPicker.open,
                      },
                    ]
                  : []
              }
            />
            <UsageButton
              sessionId={sessionId}
              turn={turn}
              role={role}
              catalog={catalog}
            />
            <ContextButton
              sessionId={sessionId}
              context={bash ? undefined : context}
              ended={ended}
              provider={provider}
              compactions={compactions ?? []}
              compacted={compactedNow}
            />
          </div>
          <span className="grow" />
          <BackgroundChip
            sessionId={sessionId}
            tasks={backgroundTasks}
            turnOpen={turnOpen}
            turnOrigin={turnOrigin}
            catalog={catalog}
            provider={provider}
          />
          {canStop && (
            <button
              className="send stop"
              type="button"
              aria-label={stopName}
              disabled={stopping}
              onClick={stop}
            >
              <Icon name="stop" />
              <span>{t("stopLabel")}</span>
            </button>
          )}
          {steers && (
            <button
              className="comp-actions comp-later"
              type="button"
              aria-label={t("queueInstead")}
              title={t("queueInstead")}
              disabled={cantSend}
              onClick={() => send(true)}
            >
              <Icon name="clock" />
            </button>
          )}
          {!locked && (
            <button
              className={bash ? "send run" : "send"}
              type="submit"
              aria-label={sendName}
              title={steers ? sendName : undefined}
              disabled={cantSend}
            >
              <Icon name={bash ? "run" : "arrowUp"} />
              {bash && <span>{t("runLabel")}</span>}
            </button>
          )}
        </div>
      </form>
      {provider && model && mode && (
        <div className="comp-under" {...drop.dropHandlers}>
          <SessionPickers
            provider={provider}
            role={role}
            composition={composition}
            model={model}
            effort={effort}
            mode={mode}
            modeCap={modeCap}
            catalog={catalog}
            turnRunning={running}
            settings={settings}
          />
        </div>
      )}
      {firstPending && (
        <p className="comp-note" role="status">
          {t("firstSending")}
        </p>
      )}
      {stranded && !locked && (
        <p className="comp-error">{t("attachStranded")}</p>
      )}
    </div>
  );
}
