import {
  useEffect,
  useId,
  useRef,
  useState,
  type FormEvent,
  type KeyboardEvent,
  type Ref,
} from "react";
import { useTranslation } from "react-i18next";

import { errorCode, interruptTurn, replyQuestion, sendMessage } from "../api";
import type {
  AgentCatalog,
  Effort,
  ErrorCode,
  PermissionMode,
  Provider,
  SessionRole,
} from "../api/types.gen";
import { Icon } from "../shell/Icon";
import "./composer.css";
import { QueueBar, type Queued } from "./QueueBar";
import { SessionPickers, type SettingsPatch } from "./SessionPickers";

// SendOutcome is how a message's POST ended: returned, its text is back in
// the box of the composer that sent it.
export type SendOutcome =
  { ok: true } | { ok: false; error: ErrorCode; returned: boolean };

// Composer: the message box of a session. Enter sends, Shift+Enter breaks
// the line. While a turn runs a message queues (the server decides) and a
// stop button interrupts the turn; the queue shows above the box. While the
// agent waits on a question, the message answers it instead (the reply's
// text, docs/events.md "question with options, Answer in the composer").
// A "!" typed first switches to bash mode, as in the Claude Code CLI: the
// text runs as a shell command in the sandbox instead of going to the agent;
// Esc or Backspace on an empty box leaves it, and so does a sent command.
export function Composer({
  sessionId,
  running,
  background = false,
  provider,
  role,
  model,
  effort,
  mode,
  modeCap,
  catalog,
  projectName,
  queue = [],
  toolSince,
  questionId,
  shellRunning = false,
  inputRef,
  onUpdated,
  onSend,
  failedSend,
  onFailedTaken,
}: {
  sessionId: string;
  running: boolean;
  // No turn runs, a background task still does: stop ends it. A message
  // sent meanwhile is sent, not queued.
  background?: boolean;
  // projectName names the project in the note under the box.
  projectName?: string;
  // The session's agent, model, effort and permission mode: pickers in the bar.
  provider?: Provider;
  // An orchestrator's model and effort are fixed by its role.
  role?: SessionRole;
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
  // A command the owner ran in bash mode still runs: stop kills it.
  shellRunning?: boolean;
  inputRef?: Ref<HTMLTextAreaElement>;
  // A model, effort or mode change the server accepted.
  onUpdated?: (fields: SettingsPatch) => void;
  // A plain message is sent: its client id (the id of its message.user or
  // message.queued), its text, when it was sent, and how its POST ended.
  // true: the parent shows it at once, so the box empties now; else the
  // text stays in the locked box until the answer. Not for an answer to a
  // question or a shell command.
  onSend?: (
    echo: { messageId: string; text: string; ts: string },
    outcome: Promise<SendOutcome>,
  ) => boolean;
  // A message of this session whose send failed after the composer that
  // sent it was gone. Taken (text into the box, its error shown, then
  // onFailedTaken) only into an empty, idle box in plain mode; until then
  // it waits.
  failedSend?: { messageId: string; text: string; error: ErrorCode };
  onFailedTaken?: (messageId: string) => void;
}) {
  const { t } = useTranslation("composer");
  const inputId = useId();
  const [text, setText] = useState("");
  const [sending, setSending] = useState(false);
  const [stopping, setStopping] = useState(false);
  const [error, setError] = useState<ErrorCode | null>(null);
  const [settingsError, setSettingsError] = useState<ErrorCode | null>(null);
  // One client id per draft: a retry after a lost answer reuses it, so the
  // server acknowledges it as a duplicate instead of sending the message twice.
  // It is renewed after a send succeeds and whenever the text changes.
  const draftId = useRef<string | null>(null);
  // Whether the draft id was made for a shell command: a draft sent in the
  // other mode is another request, never a duplicate of it.
  const draftShell = useRef(false);
  const [bashOn, setBashOn] = useState(false);
  // A waiting question ends bash mode: the answer is never a shell command,
  // and after it the composer sends messages again.
  if (questionId && bashOn) setBashOn(false);
  const bash = bashOn && !questionId;
  // The composer is mounted: a send's failure can put its text back here.
  const alive = useRef(false);
  useEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
    };
  }, []);
  // A failed send taken into the box; the parent hears of it once.
  const [taken, setTaken] = useState<{ messageId: string } | null>(null);
  const told = useRef<object | null>(null);
  if (
    failedSend &&
    failedSend.messageId !== taken?.messageId &&
    text === "" &&
    !sending &&
    !bashOn &&
    !questionId
  ) {
    setTaken({ messageId: failedSend.messageId });
    setText(failedSend.text);
    setError(failedSend.error);
  }
  useEffect(() => {
    if (taken === null || told.current === taken) return;
    told.current = taken;
    // A retry of the same text is the same message.
    draftId.current = taken.messageId;
    draftShell.current = false;
    onFailedTaken?.(taken.messageId);
  });
  // Stop ends only the owner's commands in bash mode. Outside it stop goes
  // to the turn, else to background tasks, and to the commands only with
  // neither; a turn's or background stop leaves the commands running.
  const shellStop = shellRunning && (bash || (!running && !background));

  const switchBash = (on: boolean) => {
    draftId.current = null;
    setBashOn(on);
  };

  const edit = (value: string) => {
    draftId.current = null;
    // A "!" typed or pasted first into an empty box switches to bash mode
    // and is not kept.
    if (!bash && !questionId && text === "" && value.startsWith("!")) {
      switchBash(true);
      value = value.slice(1);
    }
    setText(value);
  };

  const send = () => {
    const body = text.trim();
    if (body === "" || sending) return;
    setSending(true);
    setError(null);
    const shell = bash;
    if (draftShell.current !== shell) draftId.current = null;
    draftShell.current = shell;
    // A plain message the parent shows at once (onSend) leaves the box before
    // the server answers, which can take seconds while the session's host
    // starts. The box stays locked until then: a second send would reuse the
    // draft id, which the server drops as a duplicate. A failure puts the
    // text back with the same id, so a retry is acknowledged as a duplicate;
    // after a switch to another session there is no box: the parent keeps
    // it for the session's next composer (returned: false).
    if (!questionId && !shell) {
      setTaken(null);
      const messageId = (draftId.current ??= crypto.randomUUID());
      const draft = text;
      const outcome = sendMessage(sessionId, {
        clientId: messageId,
        text: body,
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
            setError(error);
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
    const call = questionId
      ? replyQuestion(sessionId, questionId, { text: body })
      : sendMessage(sessionId, {
          clientId: (draftId.current ??= crypto.randomUUID()),
          text: body,
          shell: true,
        });
    call
      .then(() => {
        edit("");
        // A command sent leaves bash mode, as in the CLI.
        if (shell) switchBash(false);
      })
      .catch((err: unknown) => setError(errorCode(err)))
      .finally(() => setSending(false));
  };

  const stop = () => {
    setStopping(true);
    setError(null);
    interruptTurn(
      sessionId,
      shellStop ? { shells: true } : { background: !running && background },
    )
      .catch((err: unknown) => setError(errorCode(err)))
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
      send();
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
        ? t("queue")
        : t("send");
  return (
    <div className="dock-in">
      {!bash && (
        <QueueBar sessionId={sessionId} queue={queue} toolSince={toolSince} />
      )}
      <form className={bash ? "composer bash" : "composer"} onSubmit={onSubmit}>
        <label className="sr" htmlFor={inputId}>
          {placeholder}
        </label>
        {bash && (
          <span className="bash-chip" aria-hidden="true">
            !
          </span>
        )}
        <textarea
          id={inputId}
          ref={inputRef}
          rows={2}
          placeholder={placeholder}
          value={text}
          readOnly={sending}
          aria-busy={sending}
          onChange={(e) => edit(e.target.value)}
          onKeyDown={onKeyDown}
        />
        <div className="comp-bar">
          {provider && model && mode && (
            <SessionPickers
              sessionId={sessionId}
              provider={provider}
              role={role}
              model={model}
              effort={effort}
              mode={mode}
              modeCap={modeCap}
              catalog={catalog}
              turnRunning={running}
              onUpdated={onUpdated}
              onError={setSettingsError}
            />
          )}
          <span className="grow" />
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
          <button
            className={bash ? "send run" : "send"}
            type="submit"
            aria-label={sendName}
            disabled={sending || text.trim() === ""}
          >
            <Icon name={bash ? "run" : "arrowUp"} />
            {bash && <span>{t("runLabel")}</span>}
          </button>
        </div>
      </form>
      {error && (
        <p className="comp-error" role="alert">
          {t(error, { ns: "errors" })}
        </p>
      )}
      {settingsError && (
        <p className="comp-error" role="alert">
          {t("settingsFailed")} {t(settingsError, { ns: "errors" })}
        </p>
      )}
      {projectName && (
        <p className="comp-note">{t("runsIn", { project: projectName })}</p>
      )}
    </div>
  );
}
