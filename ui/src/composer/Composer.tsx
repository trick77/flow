import {
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
  type FormEvent,
  type KeyboardEvent,
  type ReactNode,
  type Ref,
} from "react";
import { useTranslation } from "react-i18next";

import {
  answerLost,
  createIdea,
  errorCode,
  interruptTurn,
  listIdeas,
  removeQueued,
  replyQuestion,
  sendMessage,
  sendQueuedNow,
} from "../api";
import type {
  AgentCatalog,
  Attachment,
  Effort,
  ErrorCode,
  Idea,
  PermissionMode,
  Provider,
  SessionKind,
  SessionRole,
} from "../api/types.gen";
import type {
  ContextUsage,
  MessageOrigin,
  TurnOrigin,
} from "../contract/events.gen";
import { clear, notify, showFailure, useOwnedSlots } from "../notify";
import { Icon } from "../shell/Icon";
import { isComposingKey } from "../shell/composingKey";
import type { BackgroundTask, Compaction } from "../timeline/fold";
import { DropOverlay, useAttachDrop, useAttachPicker } from "./attachInput";
import { AttachmentStrip } from "./AttachmentStrip";
import {
  uploadAll,
  useAttachments,
  type AttachmentSource,
  type FailedDraft,
} from "./attachments";
import { BackgroundChip, type RunningChild } from "./BackgroundChip";
import "./composer.css";
import { ComposerActions } from "./ComposerActions";
import { ContextButton } from "./ContextButton";
import { InterruptConfirm } from "./InterruptConfirm";
import { QueueBar, type Queued } from "./QueueBar";
import { capabilitiesOf, toggledMode } from "./catalog";
import { ideaText, isIdeaDraft } from "./idea";
import { longToolAge } from "./longTool";
import { useSlashMenu } from "./SlashMenu";
import { IdeaSaved, IdeaTag } from "./IdeaNote";
import { modeKeys } from "./modes";
import {
  SessionPickers,
  settingsBusy,
  useSessionSettings,
  type SettingsPatch,
} from "./SessionPickers";
import { UsageButton } from "./UsageButton";
import { useEscapeStop, useStoppedTurn } from "./useEscapeStop";
import { useShiftTabToggle } from "./useShiftTabToggle";
import { useTurnEnded, type UsageTurn } from "./usagePopup";

const noTasks: readonly BackgroundTask[] = [];
const noItems: readonly AttachmentSource[] = [];

// ANSWER_FOLLOWS is the reply to a question answered with attachments, which a
// reply cannot carry: the answer is the message queued before it. Without the
// owner's text, whose limit is lower in a reply than in a message. Messages
// queued earlier run first, so it does not promise the next one.
const ANSWER_FOLLOWS =
  "[Flow: the owner answers with attachments, in a message of its own. End your turn now without further work; the message then reaches you, behind any queued before it.]";

// SendOutcome is how a message's POST ended: returned, its text is back in
// the box of the composer that sent it.
export type SendOutcome =
  { ok: true } | { ok: false; error: ErrorCode; returned: boolean };

// FailedSend is a send that failed after its composer was gone: what the
// session's next composer puts back, as it was sent.
export interface FailedSend {
  messageId: string;
  text: string;
  error: ErrorCode;
  // A shell command: it must not come back as a message.
  shell?: boolean;
  // The question it answered.
  questionId?: string;
  items?: readonly AttachmentSource[];
}

// KeptDraft is what a composer that goes held unsent, for the session's next
// one to go on with: the same message (clientId, when it was tried before).
export interface KeptDraft {
  text: string;
  bash: boolean;
  clientId: string | null;
  // The client id was made for a shell command.
  clientShell: boolean;
  items: readonly AttachmentSource[];
}

// useSendIdea keeps an idea for a project. One whose answer was lost may be
// kept already: sent again, it is looked for among the project's open ideas
// first.
export function useSendIdea(): (
  projectId: string,
  text: string,
) => Promise<Idea> {
  const lost = useRef<{ projectId: string; text: string } | null>(null);
  return async (projectId, text) => {
    const again =
      lost.current?.projectId === projectId && lost.current.text === text;
    try {
      const saved =
        (again &&
          (await listIdeas(projectId)).find(
            (i) => i.text === text && !i.doneAt,
          )) ||
        (await createIdea(projectId, text));
      lost.current = null;
      return saved;
    } catch (err) {
      if (answerLost(err)) lost.current = { projectId, text };
      throw err;
    }
  };
}

// Composer: the message box of a session. Enter sends, Shift+Enter breaks
// the line. While a turn runs a message queues (the server decides) and a
// stop button or Esc interrupts the turn; the queue shows above the box. With an
// agent that can (capability steer) a plain message goes into the running
// turn instead; Alt+Enter or the button next to send queues it. Ctrl+Enter
// (or Cmd) interrupts the turn and sends the message next, asked first when
// a tool has run for long. While the agent waits on a question, the message
// answers it instead (the reply's text, docs/events.md "Mock elements",
// Answer in the composer).
// A "!" typed first switches to bash mode, as in the Claude Code CLI: the
// text runs as a shell command in the sandbox instead of going to the agent;
// Esc or Backspace on an empty box leaves it, and so does a sent command.
// A text that begins with "/idea" (idea.ts) is kept as an idea of the
// session's project instead: nothing goes to the agent, whatever the turn
// does, and the images in the box stay for the next message.
// Images dropped, pasted or picked go with the next message (not with a
// shell command): uploaded on send, then referenced by it. With an answer
// they go as a message of their own, sent just before it.
// initialDraft is the first message of a session just started with images
// that the app could not send: it shows in the box, its error in a notice.
export function Composer({
  sessionId,
  project,
  running,
  background = false,
  provider,
  role,
  composition,
  kind,
  specPage = false,
  model,
  effort,
  mode,
  modeCap,
  fromSpec = false,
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
  runningChildren,
  turnOpen = false,
  turnOrigin,
  turnFrom,
  usageTurn,
  inputRef,
  onUpdated,
  onSend,
  onSending,
  failedSend,
  onFailedTaken,
  onSendLost,
  landed,
  initialDraft,
  onDraftTaken,
  kept,
  onKept,
  firstPending = false,
  status,
}: {
  sessionId: string;
  // The session's project: where an idea typed here is kept. Without it an
  // idea draft is not taken (and never sent as a message).
  project?: { id: string; name?: string };
  running: boolean;
  // No turn runs, a background task still does: stop ends it. A message
  // sent meanwhile is sent, not queued.
  background?: boolean;
  // The session's agent, model and permission mode: pickers in the row under
  // the box.
  provider?: Provider;
  // An orchestrator's model is fixed by its role.
  role?: SessionRole;
  // An orchestrator's composition id, naming its fixed model.
  composition?: string;
  // A spec session stays in plan: no mode to switch to, only spec models.
  kind?: SessionKind;
  // The spec's page shows above, not the conversation.
  specPage?: boolean;
  model?: string;
  // Not shown: a change of model or mode puts another effort back to default.
  effort?: Effort;
  mode?: PermissionMode;
  modeCap?: PermissionMode;
  // A build from a spec runs in auto, never in plan: nothing to switch to.
  fromSpec?: boolean;
  catalog?: AgentCatalog;
  queue?: readonly Queued[];
  // The earliest start of a foreground tool the running turn still runs.
  toolSince?: string;
  // The request id of the question waiting for an answer, if any.
  questionId?: string;
  // The session waits for the owner (a permission, a question, a plan): a
  // message sent into its running turn queues. A plan or a question may wait
  // with no turn running (its host stopped): a message then starts one.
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
  // The sessions this one started that run now: in the same chip.
  runningChildren?: readonly RunningChild[];
  turnOpen?: boolean;
  turnOrigin?: TurnOrigin;
  // The origin of the message that started the open turn; undefined when
  // unknown, taken as the owner's.
  turnFrom?: MessageOrigin;
  // The log's open turn, whatever the sandbox does: its end renews the cost
  // and the context popover. Absent: turnOpen.
  usageTurn?: UsageTurn;
  inputRef?: Ref<HTMLTextAreaElement>;
  // A model or mode change the server accepted.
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
  // Any send leaves the box: a message, an answer, a shell command, images.
  onSending?: () => void;
  // A message of this session whose send failed after the composer that
  // sent it was gone. Taken (text and images into the box, its error in a
  // notice, then onFailedTaken) only into an empty, idle box in plain mode;
  // until then it waits. A shell command turns bash mode on again.
  failedSend?: FailedSend;
  onFailedTaken?: (messageId: string) => void;
  // A shell command, an answer or a message with images failed after this
  // composer was gone: the parent keeps it as the next one's failedSend (a
  // plain message goes through onSend's outcome).
  onSendLost?: (lost: FailedSend) => void;
  // The session has the message of this client id (its log or its queue): a
  // draft whose send failed by its answer alone leaves the box.
  landed?: (messageId: string) => boolean;
  // A first message whose upload or send failed, to load into the box;
  // onDraftTaken is told once it is loaded, so it is loaded only once.
  initialDraft?: FailedDraft;
  onDraftTaken?: () => void;
  // What the session's composer before this one held unsent, read once at the
  // mount. onKept tells the parent what it is to keep: nothing (null) from
  // the mount on, the box's text and images as this composer goes, unless a
  // send has them (its failure hands them on: onSend, onSendLost).
  kept?: KeptDraft;
  onKept?: (draft: KeptDraft | null) => void;
  // The first message is still being sent by the app: nothing is taken
  // meanwhile, a follow-up would start the first turn before it.
  firstPending?: boolean;
  // A word on the session's state at the bar's right, before stop and
  // send (an orchestrator's: on whom its course waits).
  status?: ReactNode;
}) {
  const { t } = useTranslation("composer");
  const inputId = useId();
  const turn = usageTurn ?? { open: turnOpen };
  const ended = useTurnEnded(turn);
  const [stopped, markStopped] = useStoppedTurn(running, turn.startedAt);
  const [before] = useState(kept);
  const [text, setText] = useState(before?.text ?? "");
  const [sending, setSending] = useState(false);
  const [stopping, setStopping] = useState(false);
  // One notice slot per action: a new attempt takes its old failure down.
  const sendSlot = `composer-send-${sessionId}`;
  const stopSlot = `composer-stop-${sessionId}`;
  const settingsSlot = `composer-settings-${sessionId}`;
  // One client id per draft: a retry after a lost answer reuses it, so the
  // server acknowledges it as a duplicate instead of sending the message twice.
  // It is renewed after a send succeeds and whenever the text changes.
  const draftId = useRef<string | null>(before?.clientId ?? null);
  // Whether the draft id was made for a shell command: a draft sent in the
  // other mode is another request, never a duplicate of it.
  const draftShell = useRef(before?.clientShell ?? false);
  const settings = useSessionSettings(
    sessionId,
    { effort, role },
    onUpdated,
    (code) => {
      if (code === null) clear(settingsSlot);
      else
        showFailure(
          settingsSlot,
          `${t("settingsFailed")} ${t(code, { ns: "errors" })}`,
        );
    },
  );
  const [bashOn, setBashOn] = useState(before?.bash ?? false);
  // A waiting question ends bash mode: the answer is never a shell command,
  // and after it the composer sends messages again.
  if (questionId && bashOn) setBashOn(false);
  const bash = bashOn && !questionId;
  // A message can interrupt the turn: not a shell command, nor an answer.
  const interruptible = running && !bash && !questionId;
  // The draft's interrupt waits for a confirmation: how long the tool had run
  // when it was asked. Moot once there is nothing left to interrupt.
  const [confirming, setConfirming] = useState<string | null>(null);
  if (confirming !== null && (!interruptible || toolSince === undefined))
    setConfirming(null);
  // The composer is mounted: a send's failure can put its text back here.
  const alive = useRef(false);
  useEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
    };
  }, []);
  // Images go only with a message: a shell command carries none. Images
  // attached before a switch stay, but block the send.
  const attach = useAttachments();
  // The kept images still to be shown: their previews are made after the
  // mount.
  const [toShow, setToShow] = useState(before?.items ?? noItems);
  const showItems = attach.reset;
  useEffect(() => {
    if (toShow.length > 0) showItems(toShow);
  }, [toShow, showItems]);
  if (toShow.length > 0 && attach.items.length > 0) setToShow(noItems);
  const held = useRef({ text, bash, sending, items: toShow, onKept });
  useLayoutEffect(() => {
    const items = toShow.length > 0 ? toShow : attach.items;
    held.current = { text, bash, sending, items, onKept };
  });
  useEffect(() => {
    held.current.onKept?.(null);
    return () => {
      const { text, bash, sending, items, onKept } = held.current;
      if (sending || (text.trim() === "" && items.length === 0)) return;
      onKept?.({
        text,
        bash,
        clientId: draftId.current,
        clientShell: draftShell.current,
        items: items.map(({ id, name, mediaType, blob }) => ({
          id,
          name,
          mediaType,
          blob,
        })),
      });
    };
  }, []);
  // A failed send taken into the box; the parent hears of it once. A first
  // message still being sent, or failed and not loaded yet, goes first: it
  // takes the box, the failed send waits for it to be empty again.
  const [taken, setTaken] = useState<FailedSend | null>(null);
  const told = useRef<object | null>(null);
  if (
    failedSend &&
    failedSend.messageId !== taken?.messageId &&
    text === "" &&
    attach.items.length === 0 &&
    toShow.length === 0 &&
    !attach.busy &&
    !sending &&
    !firstPending &&
    !initialDraft &&
    !bashOn &&
    // An answer may go back to its own question, never to another one.
    (!questionId || questionId === failedSend.questionId)
  ) {
    setTaken(failedSend);
    setText(failedSend.text);
    if (failedSend.shell) setBashOn(true);
  }
  useEffect(() => {
    if (taken === null || told.current === taken) return;
    told.current = taken;
    showFailure(sendSlot, { code: taken.error });
    // A retry of the same text is the same message.
    draftId.current = taken.messageId;
    draftShell.current = taken.shell === true;
    if (taken.items?.length) attach.reset(taken.items);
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

  // The idea kept last, told under the box until the text changes.
  const [savedIdea, setSavedIdea] = useState<Idea | null>(null);

  const edit = (value: string) => {
    renewDraft();
    setConfirming(null);
    if (value !== "") setSavedIdea(null);
    // A "!" typed or pasted first into an empty box switches to bash mode
    // and is not kept.
    if (!bash && !questionId && text === "" && value.startsWith("!")) {
      switchBash(true);
      value = value.slice(1);
    }
    setText(value);
  };

  // A rejected image is told once, in a notice; the same one again is told
  // again. Another set of images takes it down.
  const attachSlot = `composer-attach-${sessionId}`;
  const attachError = attach.error;
  const dismissAttachError = attach.dismissError;
  useEffect(() => {
    if (attachError === null) return;
    showFailure(attachSlot, t(attachError));
    dismissAttachError();
  }, [attachError, attachSlot, dismissAttachError, t]);
  // The session's failures go with its composer (another session, or none).
  useOwnedSlots(sendSlot, stopSlot, settingsSlot, attachSlot);
  const attachOn = !bash;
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
  // Not into one that waits for the owner, that the agent began itself or
  // that a report or another session's message started: the host queues it
  // there. A turn whose starting message is unknown counts as the owner's,
  // and so does the one the owner's late plan or question answer started.
  const steers =
    running &&
    !waiting &&
    turnOrigin !== "provider" &&
    (turnFrom === undefined ||
      turnFrom === "user" ||
      turnFrom === "plan_reply" ||
      turnFrom === "question_reply") &&
    !bash &&
    !questionId &&
    attach.items.length === 0 &&
    capabilitiesOf(catalog, provider)?.steer === true;

  // An idea draft is kept, never sent: not as a message, an answer or with
  // images. Not in bash mode, where the text is a command.
  const idea = !bash && isIdeaDraft(text);
  const sendIdea = useSendIdea();
  const keepIdea = () => {
    const kept = ideaText(text);
    if (kept === null || !project || busy) return;
    clear(sendSlot);
    setSavedIdea(null);
    setSending(true);
    sendIdea(project.id, kept)
      .then((saved) => {
        if (!alive.current) return;
        edit("");
        setSavedIdea(saved);
      })
      .catch((err: unknown) => {
        if (alive.current) {
          showFailure(sendSlot, { code: errorCode(err) });
          return;
        }
        // The box that held the text is gone (another session shows): the
        // notice carries the idea, so it is not lost with it.
        notify({
          title: t("ideaNotSaved"),
          body: kept,
          icon: "alert",
          error: true,
        });
      })
      .finally(() => setSending(false));
  };

  // What a send that uploads first finds when its message goes out.
  const live = useRef({ interruptible, stopped, toolSince, turn });
  useLayoutEffect(() => {
    live.current = { interruptible, stopped, toolSince, turn };
  });
  // The turn (its start) a sent message interrupts already: the next one goes
  // behind it, as every interrupting message goes to the queue's head.
  const interrupted = useRef<string | undefined>(undefined);
  // interruptWith posts a message that ends the open turn. An Escape after it
  // must not stop the message's own turn; a failure takes that back, unless
  // the turn was stopped before. retry: the host may have the message from an
  // earlier try and drops this one unread, so it is sent now by its id too.
  const interruptWith = async (
    messageId: string,
    retry: boolean,
    post: () => Promise<unknown>,
  ) => {
    const before = live.current.stopped;
    const at = turn.startedAt;
    const undo = () => {
      if (live.current.turn.startedAt !== at) return;
      interrupted.current = undefined;
      if (!before) markStopped(false);
    };
    interrupted.current = at;
    markStopped(true);
    try {
      await post();
    } catch (err: unknown) {
      undo();
      throw err;
    }
    if (!retry) return;
    try {
      await sendQueuedNow(sessionId, messageId);
    } catch (err: unknown) {
      undo();
      // Out of the queue: the agent has it. Else it shows there, with its
      // own button.
      if (errorCode(err) !== "not_found")
        showFailure(stopSlot, { code: errorCode(err) });
    }
  };

  const send = (how?: "queue" | "interrupt") => {
    if (idea) {
      keepIdea();
      return;
    }
    const body = text.trim();
    if (body === "" || busy || attach.busy || stranded) return;
    const interrupts =
      how === "interrupt" &&
      interruptible &&
      !(stopped && interrupted.current === turn.startedAt);
    if (interrupts && confirming === null) {
      const duration = longToolAge(toolSince);
      if (duration !== null) {
        setConfirming(duration);
        return;
      }
    }
    setConfirming(null);
    setSavedIdea(null);
    onSending?.();
    clear(sendSlot);
    setSending(true);
    const shell = bash;
    if (draftShell.current !== shell) draftId.current = null;
    draftShell.current = shell;
    const retry = draftId.current !== null;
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
      const whenBusy = interrupts
        ? "interrupt"
        : steers
          ? how
            ? "queue"
            : "steer"
          : undefined;
      const post = () =>
        sendMessage(sessionId, {
          clientId: messageId,
          text: body,
          ...(whenBusy ? { whenBusy } : {}),
        });
      const outcome = (
        interrupts ? interruptWith(messageId, retry, post) : post()
      ).then(
        (): SendOutcome => {
          draftId.current = null;
          setText("");
          return { ok: true };
        },
        (err: unknown): SendOutcome => {
          const error = errorCode(err);
          if (alive.current) {
            setText(draft);
            showFailure(sendSlot, { code: error });
          }
          return { ok: false, error, returned: alive.current };
        },
      );
      const ts = new Date().toISOString();
      if (onSend?.({ messageId, text: body, ts }, outcome)) setText("");
      void outcome.finally(() => setSending(false));
      return;
    }
    // An answer to the waiting question goes to it, never as a message too,
    // unless it has images. On a refusal (already answered, expired) the
    // draft stays for sending.
    let call: Promise<unknown>;
    let messageId: string | undefined;
    // The message got through, the reply to the question did not.
    let answerFailed = false;
    if (questionId && items.length === 0) {
      call = replyQuestion(sessionId, questionId, { text: body });
    } else {
      const clientId = (draftId.current ??= crypto.randomUUID());
      messageId = clientId;
      const post = (attachments?: Attachment[]): Promise<unknown> => {
        // The upload took its time: only the turn meant is interrupted, and
        // no command that grew long meanwhile. Else the message queues, its
        // Interrupt & send beside it.
        const now = live.current;
        const still =
          interrupts &&
          alive.current &&
          now.interruptible &&
          now.turn.startedAt === turn.startedAt &&
          (confirming !== null || longToolAge(now.toolSince) === null);
        const go = () =>
          sendMessage(sessionId, {
            clientId,
            text: body,
            ...(still ? { whenBusy: "interrupt" } : {}),
            ...(shell ? { shell: true } : {}),
            ...(attachments ? { attachments } : {}),
          });
        return still ? interruptWith(clientId, retry, go) : go();
      };
      // The images first, one after another; a failure keeps them all for
      // a retry, which stores them again under the same ids.
      call =
        items.length === 0 ? post() : uploadAll(sessionId, items).then(post);
      // The message first: a failed upload then leaves the question open, and
      // the turn cannot end with nothing queued behind it.
      if (questionId)
        call = call.then(() =>
          replyQuestion(sessionId, questionId, { text: ANSWER_FOLLOWS }).catch(
            async (err: unknown) => {
              // With no turn open the message expired the question and runs.
              if (errorCode(err) === "request_not_pending") return;
              answerFailed = true;
              // The draft is back in the box: its message must not stay
              // queued beside what the owner makes of it.
              try {
                await removeQueued(sessionId, clientId);
              } catch (gone: unknown) {
                // Out of the queue already: the reply had arrived after all.
                if (errorCode(gone) === "not_found") return;
                // Still queued: a retry under the same id is a duplicate.
                throw err;
              }
              renewDraft();
              throw err;
            },
          ),
        );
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
      .catch((err: unknown) => {
        const error = errorCode(err);
        if (alive.current) {
          showFailure(sendSlot, { code: error });
          return;
        }
        // The box that held it is gone (another session shows). A failed
        // answer's message is in the log: under its id the parent would
        // take the draft for sent and drop it.
        onSendLost?.({
          messageId:
            answerFailed || !messageId ? crypto.randomUUID() : messageId,
          text: body,
          error,
          ...(shell ? { shell } : {}),
          ...(questionId ? { questionId } : {}),
          ...(items.length > 0
            ? {
                items: items.map(({ id, name, mediaType, blob }) => ({
                  id: answerFailed ? crypto.randomUUID() : id,
                  name,
                  mediaType,
                  blob,
                })),
              }
            : {}),
        });
      })
      .finally(() => setSending(false));
  };

  const dockRef = useRef<HTMLDivElement>(null);
  const drop = useAttachDrop(dockRef, canAttach, addFiles);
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
    showFailure(sendSlot, { code: d.error });
  };
  useEffect(() => {
    if (!initialDraft || loaded.current === initialDraft) return;
    loaded.current = initialDraft;
    load(initialDraft);
    onDraftTaken?.();
  });

  // Unchanged since its send (an edit renews the id). Not while a question
  // waits: a retry under the same id still has the reply to send.
  const dropLanded = () => {
    edit("");
    setBashOn(false);
    setToShow(noItems);
    attach.clear();
    clear(sendSlot);
  };
  useEffect(() => {
    if (sending || questionId || draftId.current === null) return;
    if (landed?.(draftId.current)) dropLanded();
  });

  const stop = () => {
    const ofTurn = running && !shellStop;
    clear(stopSlot);
    setStopping(true);
    if (ofTurn) markStopped(true);
    interruptTurn(
      sessionId,
      shellStop ? { shells: true } : { background: !running && background },
    )
      .catch((err: unknown) => {
        if (ofTurn) markStopped(false);
        showFailure(stopSlot, { code: errorCode(err) });
      })
      .finally(() => setStopping(false));
  };

  // Esc stops only the turn: background work and shell commands end by the
  // button alone, and so does a turn that goes on after a stop. In bash mode
  // Esc leaves that mode.
  const escStops = running && !bash && !stopped;
  useEscapeStop(dockRef, escStops ? stop : undefined);

  const onSubmit = (e: FormEvent) => {
    e.preventDefault();
    send();
  };

  // As in the Claude Code CLI: plan and auto back and forth. Nothing to
  // switch to: false. A press while a switch is under way is taken, not
  // passed on as focus movement.
  const toggleMode = () => {
    const next =
      kind !== "spec" &&
      provider &&
      model &&
      mode &&
      mode in modeKeys &&
      catalog
        ? toggledMode(settings.pending.mode ?? mode, catalog.modes, modeCap)
        : undefined;
    if (!next || (fromSpec && next === "plan")) return false;
    if (!settingsBusy(settings.pending)) settings.change({ mode: next });
    return true;
  };
  useShiftTabToggle(dockRef, toggleMode);

  // Flow's own commands, offered while the box holds a lone "/token". None
  // in bash mode (the text is a shell command), while a send holds the box,
  // or without a project (an idea has nowhere to go).
  const slash = useSlashMenu(text, edit, bash || busy || !project);

  const onKeyDown = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (isComposingKey(e)) return;
    if (slash.onKeyDown(e)) return;
    if (e.key === "Enter" && !e.shiftKey) {
      e.preventDefault();
      // Held: the Enter that opened this view (the box takes the focus
      // then) must not send the draft standing in it.
      // Alt first: AltGr reports Ctrl too.
      if (!e.repeat)
        send(
          e.altKey ? "queue" : e.ctrlKey || e.metaKey ? "interrupt" : undefined,
        );
      return;
    }
    if (
      e.key === "Tab" &&
      e.shiftKey &&
      !e.ctrlKey &&
      !e.altKey &&
      !e.metaKey
    ) {
      if (toggleMode()) e.preventDefault();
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
      : role === "orchestrator"
        ? t("orchestratorPlaceholder")
        : t(specPage ? "specPagePlaceholder" : "placeholder");
  const sendName = questionId
    ? t("answer")
    : bash
      ? t("runShell")
      : running
        ? t(steers ? "steer" : "queue")
        : t("send");
  const cantSend = idea
    ? busy || !project || ideaText(text) === null
    : busy || attach.busy || stranded || text.trim() === "";
  const boxClass = bash ? "composer bash" : idea ? "composer idea" : "composer";
  return (
    <div className="dock-in" ref={dockRef}>
      {!bash && (
        <QueueBar sessionId={sessionId} queue={queue} toolSince={toolSince} />
      )}
      {confirming !== null && (
        <InterruptConfirm
          duration={confirming}
          onConfirm={() => send("interrupt")}
          onCancel={() => setConfirming(null)}
        />
      )}
      <form className={boxClass} onSubmit={onSubmit}>
        {bash && (
          <span className="bash-chip" aria-hidden="true">
            !
          </span>
        )}
        <label className="sr" htmlFor={inputId}>
          {placeholder}
        </label>
        <textarea
          id={inputId}
          ref={inputRef}
          rows={2}
          placeholder={placeholder}
          value={text}
          readOnly={busy}
          aria-busy={busy}
          onChange={(e) => edit(e.target.value)}
          onKeyDown={onKeyDown}
          onPaste={drop.onPaste}
          {...slash.inputProps}
        />
        {slash.menu}
        {attach.items.length > 0 && (
          <AttachmentStrip
            items={attach.items}
            disabled={busy}
            onRemove={removeFile}
          />
        )}
        {drop.dragging && <DropOverlay />}
        <div className="comp-bar">
          {attachPicker.input}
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
              ended={ended}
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
          {idea && <IdeaTag project={project?.name} />}
          <span className="grow" />
          {status}
          <BackgroundChip
            sessionId={sessionId}
            tasks={backgroundTasks}
            runningChildren={runningChildren}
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
              title={escStops ? t("stopTitle") : undefined}
              disabled={stopping}
              onClick={stop}
            >
              <Icon name="stop" />
              <span>{t("stopLabel")}</span>
            </button>
          )}
          {steers && !idea && (
            <button
              className="comp-actions comp-later"
              type="button"
              aria-label={t("queueInstead")}
              title={t("queueInstead")}
              disabled={cantSend}
              onClick={() => send("queue")}
            >
              <Icon name="clock" />
            </button>
          )}
          <button
            className={bash ? "send run" : "send"}
            type="submit"
            aria-label={idea ? t("ideaSave") : sendName}
            title={
              idea
                ? t("ideaSave")
                : interruptible
                  ? t("sendKeys", { send: sendName })
                  : undefined
            }
            disabled={cantSend}
          >
            <Icon name={bash ? "run" : "arrowUp"} />
            {bash && <span>{t("runLabel")}</span>}
          </button>
        </div>
      </form>
      {provider && model && mode && (
        <div className="comp-under">
          <SessionPickers
            provider={provider}
            role={role}
            composition={composition}
            kind={kind}
            model={model}
            mode={mode}
            modeCap={modeCap}
            fromSpec={fromSpec}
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
      {savedIdea && !firstPending && (
        <IdeaSaved project={project?.name} createdAt={savedIdea.createdAt} />
      )}
      {stranded && !idea && <p className="comp-error">{t("attachStranded")}</p>}
    </div>
  );
}
