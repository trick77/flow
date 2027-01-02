import {
  createContext,
  memo,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
  type ReactNode,
  type RefObject,
} from "react";
import { useTranslation } from "react-i18next";

import {
  errorCode,
  sandboxBusy,
  sandboxStale,
  sandboxStartable,
  updateSession,
  type EventSourceCtor,
} from "../api";
import type {
  AgentCatalog,
  ArchiveCheck,
  Attachment,
  ErrorCode,
  Sandbox,
  SandboxState,
  SessionStatus,
  SessionRoleEntry,
  SessionSummary,
} from "../api/types.gen";
import { ChatButton } from "../chat";
import type { MessageSpec, PermissionMode } from "../contract/events.gen";
import { Composer } from "../composer";
import type { AttachmentSource, FailedDraft } from "../composer/attachments";
import type { FailedSend, KeptDraft, SendOutcome } from "../composer/Composer";
import { useComposerBox, useComposerFocus } from "../composer/useComposerFocus";
import {
  SharedUsage,
  useTurnEnded,
  useUsageReadState,
} from "../composer/usagePopup";
import {
  FactoryView,
  latest,
  workSeq,
  agentKinds,
  liveAgents,
  endedAgents,
  moneyText,
  planningOf,
  roleCosts,
  runModel,
  useRunUsage,
  withPlanning,
} from "../factory";
import { planVersions, specDoc } from "../spec/model";
import { SpecView } from "../spec/SpecView";
import { PANEL_ID, PlanPanel, ReviewPanel } from "../panel";
import { formatList, formatNumber } from "../i18n/format";
import { clear, showFailure, useOwnedSlots } from "../notify";
import {
  PreviewAskNotice,
  PreviewButton,
  PreviewPopup,
  PreviewProvider,
  previewSlot,
  useLonePreview,
  shortId,
  usePreviewSession,
  usePreviewTargets,
  type PreviewAsk,
  type PreviewGroup,
} from "../preview";
import { usePreviewsReadState } from "../preview/usePreviews";
import type { SessionPatch } from "../sidebar";
import { sectionOf, turnOpen } from "../sidebar/group";
import {
  TerminalDrawer,
  TerminalToggle,
  type EmulatorFactory,
  type WebSocketCtor,
} from "../terminal";
import {
  foldEvents,
  hostGone,
  ScheduleBar,
  Timeline,
  waitingItems,
  waits,
  useSessionStream,
} from "../timeline";
import {
  chipTasks,
  latestPlan,
  previewGroups,
  shownPlan,
  shownSchedule,
  withPreviews,
  type Folded,
  type PlanItem,
  type UserItem,
} from "../timeline/fold";
import { OpenDiff } from "../timeline/OpenDiff";
import {
  deployKey,
  DeployLines,
  madeRelease,
  releasedBy,
  useDeploys,
} from "../deploy";
import { useDeploysReadState } from "../deploy/useDeploys";
import { PlanCard } from "../timeline/PlanCard";
import { SpecPlans, type SpecPlansView } from "../timeline/SpecPlans";
import { useRevealAsk } from "../timeline/reveal";
import { OpenSession } from "../timeline/SessionLink";
import { useNow } from "../timeline/time";
import { useLogPreview } from "../timeline/useLogPreview";
import { ChildRequests } from "./ChildRequests";
import { useDetailReadState, useDiffPanel } from "./diffPanel";
import { Header } from "./Header";
import { Icon } from "./Icon";
import {
  now as nowOf,
  refused,
  stepKey,
  waitsAtStep,
  type Now,
} from "../course/model";
import { RefusalCard } from "../course/RefusalCard";
import { BuildChoice, buildWaits, type BuildWay } from "../course/BuildChoice";
import { RecapFrame } from "./RecapFrame";
import { FrozenBar, SpecMark } from "./SpecBar";
import { useSessionRoles } from "./useSessionRoles";
import { useWayView, WayRoles } from "./Way";
import { CAP_MS, LATE_MS, viewReady, type ReadyInput } from "./ready";
import type { Recap } from "./Recap";
import { repoName } from "./repos";
import { buildOf, specFrozen, type SpecLinks } from "./specs";
import { useSay, waitOf, WaitingOn, WaitLine } from "../course/WaitLine";
import { Segment } from "./Segment";
import { useSessionTitle } from "./sessionTitle";
import { setTalksOf, talksOf } from "./talks";
import { useMarkSeen } from "./useMarkSeen";
import { useEscapeClose } from "./useEscapeClose";
import { useMenu } from "./useMenu";
import { NARROW, useMediaQuery } from "./useMediaQuery";
import { useSandboxStep } from "./sandboxStep";
import { useSandboxStart } from "./useSandboxStart";
import { releasedIn } from "./warm";
import "./shell.css";

// SandboxNotice stands in for a session's history while its sandbox does not
// run: the log lives in the sandbox, so the timeline stays empty until it
// starts. Start is the Settings page's start; the state that follows comes
// from the app stream. Mount it with key={state}: a new state clears its
// error.
// While starting, the step that runs (step) is named when one is known.
function SandboxNotice({
  state,
  busy,
  step,
}: {
  state: SandboxState;
  // busy: an operation runs on the sandbox now; no start is offered then.
  busy: boolean;
  step?: Pick<Sandbox, "step" | "stepRepo">;
}) {
  const { t } = useTranslation("shell");
  const stepText = useSandboxStep()(step);
  const { starting, failed, start } = useSandboxStart(`${state}:${busy}`);
  const sb = { state, busy };
  const text = sandboxStale(sb)
    ? state === "setup"
      ? t("sandboxSetupStale")
      : t("sandboxStopStale")
    : state === "stopping"
      ? t("sandboxStopping")
      : starting || busy
        ? (stepText ?? t("sandboxStarting"))
        : state === "failed"
          ? t("sandboxFailed")
          : t("sandboxStopped");
  const startable = !starting && sandboxStartable(sb);
  return (
    <div className="confirm sandbox-notice" role="status">
      {text}
      {failed && (
        <p className="hdr-confirm-err" role="alert">
          {t(failed, { ns: "errors" })}
        </p>
      )}
      {startable && (
        <div className="row-inline">
          <button type="button" className="btn sm primary" onClick={start}>
            {t("startSandbox")}
          </button>
        </div>
      )}
    </div>
  );
}

// ArchiveLoss lists what an archive would lose: per repository its changed
// files and unpushed commits, then the other files of the session folder
// (noRepos, the session has no worktree there: all its files); check null:
// the sandbox is stopped and nothing could be checked.
function ArchiveLoss({
  check,
  noRepos,
}: {
  check: ArchiveCheck | null;
  noRepos: boolean;
}) {
  const { t } = useTranslation("shell");
  // Ignored files are never counted (node_modules would always ask): the
  // confirm says they go too.
  const ignored = <p className="archive-loss">{t("archiveIgnored")}</p>;
  if (check === null || !check.reachable) {
    return (
      <>
        <p className="archive-loss">{t("archiveUnchecked")}</p>
        {ignored}
      </>
    );
  }
  const count = (
    key:
      | "archiveChangedFiles"
      | "archiveUnpushedCommits"
      | "archiveStrayFiles"
      | "archiveFiles",
    n: number,
  ) => t(key, { count: n, n: formatNumber(n) });
  const lines = check.repos.map((r) => {
    const parts: string[] = [];
    if (r.changedFiles > 0) {
      parts.push(count("archiveChangedFiles", r.changedFiles));
    }
    if (r.unpushedCommits > 0) {
      parts.push(count("archiveUnpushedCommits", r.unpushedCommits));
    }
    return t("archiveLossRepo", {
      repo: repoName(r.repo),
      parts: parts.join(", "),
    });
  });
  if (check.strayFiles > 0) {
    lines.push(
      count(noRepos ? "archiveFiles" : "archiveStrayFiles", check.strayFiles),
    );
  }
  return (
    <>
      {lines.length > 0 && (
        <ul className="archive-loss">
          {lines.map((l) => (
            <li key={l}>{l}</li>
          ))}
        </ul>
      )}
      {ignored}
    </>
  );
}

// ArchiveConfirm asks before an archive that would lose work: what it
// would lose (check), Archive and Cancel (Escape too). A
// session view that cannot render shows it too, so the session can still go.
export function ArchiveConfirm({
  title,
  check,
  noRepos,
  onConfirm,
  onCancel,
}: {
  title: string;
  check: ArchiveCheck | null;
  noRepos: boolean;
  onConfirm: () => void;
  onCancel: () => void;
}) {
  const { t } = useTranslation("shell");
  const box = useRef<HTMLDivElement>(null);
  useEscapeClose(box, onCancel);
  return (
    <div
      ref={box}
      className="confirm hdr-confirm"
      role="alertdialog"
      aria-label={t("archive")}
    >
      {t("confirmArchive", { title })}
      <ArchiveLoss check={check} noRepos={noRepos} />
      <div className="row-inline">
        <button type="button" className="btn sm danger" onClick={onConfirm}>
          {t("confirmArchiveAction")}
        </button>
        <button type="button" className="btn sm ghost" onClick={onCancel}>
          {t("cancel")}
        </button>
      </div>
    </div>
  );
}

// MoreMenu holds, on phones (COMPACT), the diff panel toggle, the plan
// toggle (disabled while the session has no plan) and the Preview list
// (while there is something to open: previews), so the session title keeps
// its room in the header. Choosing an item closes the menu and puts the
// focus back on its button; Up and Down move, Escape closes. Preview opens
// a lone target at once, else its list under the same button.
function MoreMenu({
  buttonRef,
  panelOpen,
  onTogglePanel,
  planOpen,
  hasPlan,
  onTogglePlan,
  sessionId,
  previewsOn,
  groups,
}: {
  buttonRef: RefObject<HTMLButtonElement | null>;
  panelOpen: boolean;
  onTogglePanel: () => void;
  planOpen: boolean;
  hasPlan: boolean;
  onTogglePlan: () => void;
  sessionId: string;
  // previewsOn: the session's ports are read (shared poll).
  previewsOn: boolean;
  groups: PreviewGroup[];
}) {
  const { t } = useTranslation("shell");
  const { open, setOpen, wrap, menu, onKeyDown } = useMenu({ buttonRef });
  const previews = usePreviewTargets(sessionId, previewsOn, groups);
  const lone = useLonePreview(sessionId, previews);
  // The list's state is the session's: a card's "+n more" opens it too.
  const pv = usePreviewSession();
  const previewOpen = pv?.listOpen ?? false;
  const setPreviewOpen = (o: boolean) => {
    if (o) pv?.openList();
    else if (pv?.listOpen) pv.closeList();
  };

  const choose = (action: () => void) => {
    setOpen(false);
    buttonRef.current?.focus();
    action();
  };

  return (
    <div className="more-wrap" ref={wrap} onKeyDown={onKeyDown}>
      <button
        ref={buttonRef}
        type="button"
        className="icon-btn"
        aria-label={t("more")}
        title={t("more")}
        aria-haspopup="menu"
        aria-expanded={open}
        onClick={() => {
          setPreviewOpen(false);
          setOpen((o) => !o);
        }}
      >
        <Icon name="more" />
      </button>
      {previewOpen && previews && (
        <PreviewPopup
          key={sessionId}
          sessionId={sessionId}
          targets={previews}
          anchor={buttonRef}
          className="pv-compact"
          ask={pv?.ask}
          onClose={() => setPreviewOpen(false)}
        />
      )}
      {open && (
        <div
          className="pop down more-pop"
          role="menu"
          aria-label={t("moreMenu")}
          ref={menu}
        >
          <button
            type="button"
            className="opt"
            role="menuitemcheckbox"
            aria-checked={panelOpen}
            aria-controls={panelOpen ? PANEL_ID : undefined}
            onClick={() => choose(onTogglePanel)}
          >
            <Icon name="panelRight" />
            <span className="grow">{t("panelItem")}</span>
          </button>
          <button
            type="button"
            className="opt"
            role="menuitemcheckbox"
            aria-checked={planOpen}
            aria-controls={planOpen ? PANEL_ID : undefined}
            disabled={!hasPlan}
            title={hasPlan ? undefined : t("noPlan")}
            onClick={() => choose(onTogglePlan)}
          >
            <Icon name="map" />
            <span className="grow">{t("planItem")}</span>
          </button>
          {previews && (
            <button
              type="button"
              className="opt"
              role="menuitem"
              title={lone?.hint}
              aria-haspopup={lone ? undefined : "menu"}
              onClick={() => {
                if (lone) {
                  choose(() => lone.open(buttonRef.current));
                  return;
                }
                setOpen(false);
                setPreviewOpen(true);
              }}
            >
              <Icon name="external" />
              <span className="grow">{t("menuItem", { ns: "preview" })}</span>
            </button>
          )}
        </div>
      )}
    </div>
  );
}

// Echo is a message as the browser sent it, shown before the log has it:
// messageId is the send's client id, which its message.user and
// message.queued carry. The first message of a session just started stands
// above all the log holds; one sent from the composer below it (Sent).
// attachments: the images a first message goes with, uploaded by the app
// after the start (the composer's own echoes carry none). spec: the spec a
// build starts from, its card shown until the log's (with the plan) takes
// over.
export type Echo = {
  messageId: string;
  text: string;
  ts: string;
  attachments?: Attachment[];
  spec?: MessageSpec;
};

// Sent is a message sent from the composer that the log does not hold yet.
// Its echo shows at the end of the timeline, with the working row under it,
// until the log has it.
export type Sent = Echo & {
  // The server took it: its POST answered.
  answered?: boolean;
  // Its POST failed while the composer that sent it was gone: no echo; the
  // next composer of the session that can takes the text back (failedSend).
  failed?: ErrorCode;
  // What else a failed send carried, for the composer taking it back.
  shell?: boolean;
  questionId?: string;
  items?: readonly AttachmentSource[];
};

// Sends is what a session's view needs of its composer's sends across a
// switch: the ones not in the log yet, in send order, and last, the one
// sent last, for withSent's bridge.
export type Sends = { list: readonly Sent[]; last?: Echo };

// landedIn tells whether the log holds the message: a user item of its id,
// or the queue.
function landedIn(folded: Folded, id: string): boolean {
  const prefix = `msg:${id}:`;
  return (
    folded.items.some((i) => i.type === "user" && i.key.startsWith(prefix)) ||
    folded.queue.some((q) => q.messageId === id)
  );
}

// The sends per session, outside the view: a send to a sandbox that starts
// can take a minute, and a switch to another session and back must find it
// (its stream state survives in useSessionStream's cache too). An entry
// ends when the log holds the message (a mounted view sees that), when its
// POST failed (the composer that sent it put the text back; if that one was
// gone, it stays as failed until a composer of the session takes it), when
// no view of the session was mounted for ANSWERED_MS after its answer, and
// with the session's archive (forgetSends).
const NO_SENDS: Sends = { list: [] };
const sendStore = new Map<string, Sends>();
const sendListeners = new Set<() => void>();
// The views of each session mounted now, and the drop timer of a session
// with none.
const views = new Map<string, number>();
const dropTimers = new Map<string, ReturnType<typeof setTimeout>>();
// The message's event follows the answer within moments; a view that comes
// back later reads the message from the log.
const ANSWERED_MS = 10_000;
// turn.started and session.status follow message.user at once: a bridge
// this long with no turn means none comes (an idle session's message).
const BRIDGE_MS = 2_000;

// The sessions forgetSends was called for: a send of one that ends later is
// kept no more, nobody would take it.
const forgotten = new Set<string>();
// The tracked sends whose POST has not ended, those that queue (never in the
// store) among them.
const openPosts = new Set<Promise<SendOutcome>>();
// What each session's last composer held unsent as it went (another session
// shows), until the next one takes it or the session's archive.
const keptDrafts = new Map<string, KeptDraft>();

function keepDraft(sessionId: string, draft: KeptDraft | null): void {
  if (draft === null) keptDrafts.delete(sessionId);
  else if (!forgotten.has(sessionId)) keptDrafts.set(sessionId, draft);
}

function updateSends(sessionId: string, fn: (s: Sends) => Sends): void {
  if (forgotten.has(sessionId)) return;
  const prev = sendStore.get(sessionId) ?? NO_SENDS;
  const next = fn(prev);
  if (next === prev) return;
  if (next.list.length > 0 || next.last !== undefined) {
    sendStore.set(sessionId, next);
  } else {
    sendStore.delete(sessionId);
    cancelDrop(sessionId);
  }
  for (const l of sendListeners) l();
}

function subscribeSends(l: () => void): () => void {
  sendListeners.add(l);
  return () => sendListeners.delete(l);
}

function cancelDrop(sessionId: string): void {
  const t = dropTimers.get(sessionId);
  if (t !== undefined) clearTimeout(t);
  dropTimers.delete(sessionId);
}

// pending: the send's POST has not answered yet.
const pending = (s: Sends, id: string) =>
  s.list.some((x) => x.messageId === id && !x.answered && !x.failed);

// scheduleDrop drops a session's answered sends and its bridge ANSWERED_MS
// from now, unless a view of it mounts meanwhile.
function scheduleDrop(sessionId: string): void {
  cancelDrop(sessionId);
  if ((views.get(sessionId) ?? 0) > 0) return;
  const s = sendStore.get(sessionId);
  if (!s || (s.last === undefined && !s.list.some((x) => x.answered))) return;
  dropTimers.set(
    sessionId,
    setTimeout(() => {
      dropTimers.delete(sessionId);
      updateSends(sessionId, (s) => ({
        list: s.list.filter((x) => !x.answered),
        last: s.last && pending(s, s.last.messageId) ? s.last : undefined,
      }));
    }, ANSWERED_MS),
  );
}

// trackSend remembers a send while its POST is open (outcome: how it ended)
// and after, and tells whether its echo shows. While a turn runs (running,
// per the events) a send queues: no echo, the queue bar shows it within
// moments; the text stays in the box until the answer. Behind a message not
// in the log yet it shows after that one's.
export function trackSend(
  sessionId: string,
  e: Echo,
  outcome: Promise<SendOutcome>,
  running: boolean,
): boolean {
  const id = e.messageId;
  if (!running) {
    updateSends(sessionId, (s) => ({
      list: [...s.list.filter((x) => x.messageId !== id), e],
      last: e,
    }));
  }
  openPosts.add(outcome);
  void outcome.then((r) => {
    openPosts.delete(outcome);
    if (r.ok) {
      updateSends(sessionId, (s) =>
        pending(s, id)
          ? {
              ...s,
              list: s.list.map((x) =>
                x.messageId === id ? { ...x, answered: true } : x,
              ),
            }
          : s,
      );
      scheduleDrop(sessionId);
      return;
    }
    updateSends(sessionId, (s) => ({
      list: [
        ...s.list.filter((x) => x.messageId !== id),
        ...(r.returned ? [] : [{ ...e, failed: r.error }]),
      ],
      last: s.last?.messageId === id ? undefined : s.last,
    }));
  });
  return !running;
}

// holdsSends: a reload now would lose a message, one whose POST is still
// open, a failed one no composer has taken back yet, or the draft of a
// session not shown.
export function holdsSends(): boolean {
  if (openPosts.size > 0 || keptDrafts.size > 0) return true;
  for (const s of sendStore.values()) {
    if (s.list.some((x) => x.failed)) return true;
  }
  return false;
}

// keepFailed keeps a send that was never tracked (a shell command, an answer,
// a message with images) and failed after its composer was gone.
export function keepFailed(sessionId: string, s: FailedSend): void {
  const { error, ...rest } = s;
  updateSends(sessionId, (prev) => ({
    ...prev,
    list: [
      ...prev.list.filter((x) => x.messageId !== s.messageId),
      { ...rest, ts: new Date().toISOString(), failed: error },
    ],
  }));
}

// takeFailed ends a failed send whose text a composer took back.
export function takeFailed(sessionId: string, id: string): void {
  updateSends(sessionId, (s) =>
    s.list.some((x) => x.messageId === id)
      ? { ...s, list: s.list.filter((x) => x.messageId !== id) }
      : s,
  );
}

// forgetSends drops a session's sends and its draft (its archive) and takes no
// more of it.
export function forgetSends(sessionId: string): void {
  updateSends(sessionId, () => NO_SENDS);
  cancelDrop(sessionId);
  keptDrafts.delete(sessionId);
  forgotten.add(sessionId);
}

// clearSends forgets every send and draft (tests).
export function clearSends(): void {
  for (const t of dropTimers.values()) clearTimeout(t);
  dropTimers.clear();
  sendStore.clear();
  forgotten.clear();
  openPosts.clear();
  keptDrafts.clear();
}

// useSends is the session's sends. The ones the log holds go: from there on
// it shows them, a read-back after a reconnect included. While a view of
// the session is mounted an answered send stays until then; the drop of
// ANSWERED_MS runs only while none is. The bridge ends BRIDGE_MS after its
// message landed.
export function useSends(sessionId: string, folded: Folded): Sends {
  const sends = useSyncExternalStore(
    subscribeSends,
    () => sendStore.get(sessionId) ?? NO_SENDS,
  );
  useEffect(() => {
    views.set(sessionId, (views.get(sessionId) ?? 0) + 1);
    cancelDrop(sessionId);
    return () => {
      const n = (views.get(sessionId) ?? 1) - 1;
      if (n > 0) views.set(sessionId, n);
      else views.delete(sessionId);
      scheduleDrop(sessionId);
    };
  }, [sessionId]);
  useEffect(() => {
    updateSends(sessionId, (s) =>
      s.list.some((x) => landedIn(folded, x.messageId))
        ? { ...s, list: s.list.filter((x) => !landedIn(folded, x.messageId)) }
        : s,
    );
  }, [sessionId, folded]);
  const landed =
    sends.last && landedIn(folded, sends.last.messageId)
      ? sends.last.messageId
      : undefined;
  useEffect(() => {
    if (landed === undefined) return;
    const t = setTimeout(
      () =>
        updateSends(sessionId, (s) =>
          s.last?.messageId === landed ? { ...s, last: undefined } : s,
        ),
      BRIDGE_MS,
    );
    return () => clearTimeout(t);
  }, [sessionId, landed]);
  return sends;
}

// withSent is the timeline as shown with the composer's sends: the echo of
// each one the log does not hold yet at the end, in send order (a
// session.resumed that came meanwhile stands above them, as in the log),
// and working: the working row shows for them, its clock counting from the
// first. Down, the stream delivers nothing: only a send whose POST is still
// open (it starts the sandbox) shows. Once the log has the message the
// events rule, but for one bridge: the message sent last is the last item
// and nothing was read after it, or only its turn's start (turn.started
// and session.status follow it at once). Never while down: the session's
// row is the truth there.
function withSent(
  base: Folded,
  { list, last }: Sends,
  down: boolean,
): { folded: Folded; working: boolean } {
  const echoes = list.filter(
    (s) => !s.failed && !(down && s.answered) && !landedIn(base, s.messageId),
  );
  if (echoes.length > 0) {
    const items: UserItem[] = echoes.map((s) => ({
      type: "user",
      key: `echo:${s.messageId}`,
      text: s.text,
      ts: s.ts,
      origin: "user",
    }));
    return {
      folded: {
        ...base,
        items: [...base.items, ...items],
        turnStartedAt: echoes[0].ts,
      },
      working: true,
    };
  }
  const tail = base.items[base.items.length - 1];
  const prefix = `msg:${last?.messageId}:`;
  const none = { folded: base, working: false };
  if (
    down ||
    last === undefined ||
    tail?.type !== "user" ||
    !tail.key.startsWith(prefix)
  ) {
    return none;
  }
  const seq = Number(tail.key.slice(prefix.length));
  if (!base.turnOpen && base.readSeq !== seq) return none;
  // The row keeps the echo's clock while it bridges.
  return { folded: { ...base, turnStartedAt: last.ts }, working: true };
}

// shownPreview is a preview as shown with the session's live status: its
// waiting cards stay only while that status waits on the owner, the page
// being read once (it never hears a request settle).
function shownPreview(preview: Folded, status: SessionStatus): Folded {
  if (status === "approval" || status === "question" || status === "plan")
    return preview;
  return {
    ...preview,
    items: preview.items.filter((item) => !waits(item)),
    status,
    pendingQuestion: undefined,
  };
}

// shownTimeline is the session's timeline as shown, and whether the working
// row shows for a send (withSent). Down, the agent process went with the
// sandbox: its tasks run no more (hostGone). The agent's preview addresses
// get their card below its text: the session's short id names its preview
// hosts, the log does not know it. The start's echo stands above the log
// until its own message.user is folded.
export function shownTimeline(
  folded: Folded,
  {
    down,
    short,
    sends,
    echo,
  }: {
    down: boolean;
    short: string;
    sends: Sends;
    echo?: Echo;
  },
): { folded: Folded; working: boolean } {
  const base = withPreviews(down ? hostGone(folded) : folded, short);
  const view = withSent(base, sends, down);
  const prefix = `msg:${echo?.messageId}:`;
  if (
    !echo ||
    folded.items.some((i) => i.type === "user" && i.key.startsWith(prefix))
  )
    return view;
  const item: UserItem = {
    type: "user",
    key: `echo:${echo.messageId}`,
    text: echo.text,
    ts: echo.ts,
    origin: "user",
    ...(echo.attachments ? { attachments: echo.attachments } : {}),
    ...(echo.spec ? { spec: echo.spec } : {}),
  };
  return {
    ...view,
    folded: {
      ...view.folded,
      ended: true,
      items: [item, ...view.folded.items],
    },
  };
}

// useFilled says whether the view shows its content: once all it waits for is
// in (viewReady), for good. It is set during render, so what completes the
// view and the view's showing are one commit. onReady is told in a layout
// effect: the children's, which place their scroll, ran before it.
function useFilled(
  input: Omit<ReadyInput, "late" | "capped">,
  onReady?: () => void,
): boolean {
  const [past, setPast] = useState<"late" | "capped">();
  const [filled, setFilled] = useState(false);
  const ready =
    filled ||
    viewReady({
      ...input,
      late: past !== undefined,
      capped: past === "capped",
    });
  if (ready && !filled) setFilled(true);
  useEffect(() => {
    if (ready) return;
    const late = setTimeout(() => setPast("late"), LATE_MS);
    const cap = setTimeout(() => setPast("capped"), CAP_MS);
    return () => {
      clearTimeout(late);
      clearTimeout(cap);
    };
  }, [ready]);
  const told = useRef(onReady);
  useLayoutEffect(() => {
    told.current = onReady;
  });
  useLayoutEffect(() => {
    if (ready) told.current?.();
  }, [ready]);
  return ready;
}

// Staged: the view is on the stage (App.tsx). Only the small parts below read
// it: taken off the stage, the view shows without its content being rendered
// a second time.
const Staged = createContext(false);

// ViewSection is the view's own element. staged is laid out but invisible,
// filling shows only what is final already.
function ViewSection({
  panel,
  filled,
  hidden,
  children,
}: {
  panel: boolean;
  filled: boolean;
  hidden?: boolean;
  children: ReactNode;
}) {
  const { t } = useTranslation("shell");
  const staged = useContext(Staged);
  return (
    <section
      className={
        "view session-view" +
        (panel ? " panel-open" : "") +
        (staged ? " staged" : "") +
        (filled ? "" : " filling")
      }
      aria-label={t("session")}
      hidden={hidden}
    >
      {children}
    </section>
  );
}

function ViewChatButton({ hidden }: { hidden?: boolean }) {
  const staged = useContext(Staged);
  return <ChatButton hidden={hidden || staged} />;
}

function ViewAskNotice(props: Parameters<typeof PreviewAskNotice>[0]) {
  const staged = useContext(Staged);
  return <PreviewAskNotice {...props} shown={props.shown && !staged} />;
}

// ViewPreviews: the asked list takes the focus as it opens, not before it can.
function ViewPreviews(props: Parameters<typeof PreviewProvider>[0]) {
  const staged = useContext(Staged);
  return <PreviewProvider {...props} ask={staged ? undefined : props.ask} />;
}

function MarkSeen(props: Parameters<typeof useMarkSeen>[0]) {
  const staged = useContext(Staged);
  useMarkSeen({ ...props, shown: props.shown && !staged });
  return null;
}

// ComposerFocus: the composer takes the focus when the session shows and on
// the way to the conversation; on the way back the switch keeps it.
// Invisible, it takes none. It hears of the box itself (heardRef), which often
// comes after the view: the view need not render again for it.
// The box may show well after the owner asked for the view (shown, not yet
// filled): a focus they moved meanwhile is theirs.
function ComposerFocus({
  input,
  heardRef,
  shown,
  filled,
  talking,
}: {
  input: RefObject<HTMLTextAreaElement | null>;
  heardRef: RefObject<BoxRef | null>;
  shown: boolean;
  filled: boolean;
  talking: boolean;
}) {
  const [box, tell, boxed] = useComposerBox();
  useLayoutEffect(() => {
    heardRef.current = tell;
    tell(input.current);
    return () => {
      heardRef.current = null;
    };
  }, [heardRef, tell, input]);
  const at = !useContext(Staged) && shown && filled && boxed;
  const opener = useRef<Element | null>(null);
  useLayoutEffect(() => {
    if (shown) opener.current = document.activeElement;
  }, [shown]);
  useComposerFocus(box, at ? "shown" : undefined, opener);
  useComposerFocus(box, at && talking ? "talking" : undefined, opener);
  // The view is there: from now on the owner's own switch asks.
  useEffect(() => {
    if (at) opener.current = null;
  }, [at]);
  return null;
}

type BoxRef = (el: HTMLTextAreaElement | null) => void;

// SessionView is one session. Mount it with key={session.id}: a switch starts
// a fresh stream. A child (main is its main session) is only looked at, any
// other session worked with.
// staged: laid out where it will stand, but invisible until it is ready
// (App.tsx). It reads as a shown view does and counts as not seen.
export function SessionView({
  main,
  staged = false,
  ...props
}: Parameters<typeof MainView>[0] & {
  main?: SessionSummary;
  staged?: boolean;
}) {
  return (
    <Staged value={staged}>
      {main ? <ChildBody main={main} {...props} /> : <MainBody {...props} />}
    </Staged>
  );
}

// childBarKey words a started session's bar: who started it (its main
// session, a spec or a build) and the session to talk to (lead: that one, or
// the build once the spec is built).
function childBarKey(main: SessionSummary, lead: SessionSummary) {
  const leadKind =
    lead.kind === "spec"
      ? "spec"
      : lead.kind === "build" || lead.course
        ? "build"
        : undefined;
  if (main.kind === "spec")
    return leadKind === "build" ? "childSpecBuilt" : "childSpec";
  return leadKind === "build" ? "childBuild" : "childOther";
}

// The plan a wait line decides, behind a closed disclosure in the Next card:
// the wait line carries the buttons, the card stays bare.
function PlanPeek({
  label,
  plan,
  sessionId,
  modes,
  modeCap,
}: {
  label: string;
  plan: PlanItem;
  sessionId: string;
  modes?: readonly PermissionMode[];
  modeCap?: PermissionMode;
}) {
  const [open, setOpen] = useState(false);
  return (
    <details
      className="factory-plan"
      open={open}
      onToggle={(e) => setOpen(e.currentTarget.open)}
    >
      <summary
        onClick={(e) => {
          e.preventDefault();
          setOpen((o) => !o);
        }}
      >
        {label}
      </summary>
      <PlanCard
        item={plan}
        sessionId={sessionId}
        modes={modes}
        modeCap={modeCap}
        bare
      />
    </details>
  );
}

// How long after a turn's end the server may still lack it, as UsageButton's
// popup (usagePopup.ts SETTLE_MS).
const JUST_ENDED_MS = 3000;

// FactoryHost is the orchestrator page's factory view: it reads the usage on
// the session's turns and on a child leaving working, builds the run model
// and passes the slots MainView built to FactoryView.
function FactoryHost({
  session,
  sessions,
  started,
  projectName,
  catalog,
  roles,
  now,
  recap,
  asks,
  sending,
  folded,
  shown,
  next,
  cards,
  ready,
  talking,
  conversation,
  composer,
  bar,
  onTalk,
}: {
  session: SessionSummary;
  sessions: readonly SessionSummary[];
  started: readonly SessionSummary[];
  projectName?: string;
  catalog?: AgentCatalog;
  // roles: who works in the build, as the recap's way lists them too.
  roles?: readonly SessionRoleEntry[];
  now: Now | undefined;
  recap: Recap;
  asks: boolean;
  sending: boolean;
  folded: Folded;
  shown: Folded;
  next: ReactNode;
  cards: ReactNode;
  ready: boolean;
  talking: boolean;
  conversation: ReactNode;
  composer: ReactNode;
  bar: ReactNode;
  onTalk: () => void;
}) {
  const nowMs = useNow();
  const ended = useTurnEnded({
    open: folded.turnOpen,
    startedAt: folded.turnStartedAt,
  });
  // The turn end just seen: the usage read retries as the composer's popup
  // does while the server may still lack it (SETTLE_MS in usagePopup.ts).
  const [settled, setSettled] = useState({
    ends: ended.ends,
    at: -Infinity,
  });
  if (settled.ends !== ended.ends) {
    setSettled({ ends: ended.ends, at: nowMs });
  }
  const lastEnd = settled.ends === ended.ends ? settled.at : nowMs;
  const justEnded = ended.ends > 0 && nowMs - lastEnd < JUST_ENDED_MS;
  const live = useMemo(() => liveAgents(folded), [folded]);
  const done = useMemo(() => endedAgents(folded), [folded]);
  const read = useRunUsage(session.id, ended.ends, justEnded, started, {
    course: session.course,
    live,
    working: session.status === "working",
  });
  const planning = useMemo(
    () => planningOf(session, sessions),
    [session, sessions],
  );
  const run = useMemo(
    () =>
      withPlanning(
        runModel(session, started, read.usage, live, nowMs, done),
        planning,
        sessions,
        read.usage,
        nowMs,
      ),
    [session, sessions, started, planning, read.usage, live, nowMs, done],
  );
  const way = useWayView(session, catalog, roles, (listed) => {
    const costs = roleCosts(read.usage, listed, agentKinds(folded));
    return {
      roles: costs.roles.map(moneyText),
      other: costs.other && moneyText(costs.other),
    };
  });
  const worked = workSeq(session.course);
  const latestView = useMemo(
    () => latest(shown.items, worked),
    [shown.items, worked],
  );
  // The composer's cost popover opens over the Summary's cost.
  const { state, refresh } = read.reading;
  const shared = useMemo(
    () => ({ sessionId: session.id, state, refresh }),
    [session.id, state, refresh],
  );
  return (
    <SharedUsage value={shared}>
      <FactoryView
        session={session}
        projectName={projectName}
        run={run}
        usage={{ stale: read.stale, failed: read.failed }}
        now={now}
        recap={recap}
        latest={latestView}
        next={next}
        asks={asks}
        sending={sending}
        cards={cards}
        ready={ready}
        talking={talking}
        bar={bar}
        onTalk={onTalk}
        conversation={conversation}
        roles={way && way.roles.length > 0 && <WayRoles roles={way.roles} />}
        composer={composer}
        catalog={catalog}
      />
    </SharedUsage>
  );
}

// ChildView is a session another one started: its log, read-only,
// with its own recap; the bar in place of the
// composer leads to the session to talk to. What it asks is asked in its
// main session's view (ChildRequests).
function ChildView({
  session,
  main,
  sessions = noSessions,
  sandbox,
  projectName,
  projectScratch,
  EventSource,
  onStatus,
  hidden,
  onReady,
}: {
  // As MainView's.
  onReady?: () => void;
  session: SessionSummary;
  main: SessionSummary;
  sessions?: readonly SessionSummary[];
  sandbox?: Sandbox;
  projectName?: string;
  projectScratch?: boolean;
  EventSource?: EventSourceCtor;
  onStatus?: (status: SessionStatus) => void;
  hidden?: boolean;
}) {
  const { t } = useTranslation("shell");
  const titleOf = useSessionTitle();
  const open = useContext(OpenSession);
  // As in MainView: down, the row tells the truth.
  const downState = sandbox?.state !== "warm" ? sandbox?.state : undefined;
  const down = downState !== undefined;
  // Ended, too: a host killed before it logged its turn's end leaves the turn
  // open in the log for good.
  const gone = down || session.endedAt !== undefined;
  const stream = useSessionStream(session.id, {
    EventSource,
    onStatus: gone ? undefined : onStatus,
    sinceSeq: session.lastSeq,
  });
  const shown = useMemo(() => {
    const folded = foldEvents(stream);
    return gone ? hostGone(folded) : folded;
  }, [stream, gone]);
  const status = gone ? session.status : (shown.status ?? session.status);
  const turnOpen = !gone && shown.turnOpen;
  // The same diff panel as a main session's: its toggle, its repos menu, a
  // files card opening it. No plan panel: the child is only looked at. A
  // child working in its lead's worktrees (worksIn) has none of its own:
  // the panel reads the lead's, whose repos and branch it shows already.
  const [panelOpen, setPanelOpen] = useState(false);
  const diffSession = session.worksIn || session.id;
  const diff = useDiffPanel({
    sessionId: diffSession,
    sessionRepos: session.repos,
    turnOpen,
    // Its own calls and tasks; working in the lead's worktrees, the lead's
    // summary changes too (published on a status change, a turn's end).
    touches: `${shown.fileTouches}|${shown.backgroundTasks.length}|${
      session.worksIn ? `${main.status}:${main.lastActivityAt}` : ""
    }`,
    viewShown: !hidden,
    warm: sandbox?.state === "warm",
    open: panelOpen,
    show: setPanelOpen,
  });
  const detail = useDetailReadState(diffSession);
  const [rested, setRested] = useState(false);
  const onRested = useCallback(() => setRested(true), []);
  const filled = useFilled(
    {
      down,
      kind: "child",
      log: { ended: shown.ended || rested, previewing: false },
      detail,
    },
    onReady,
  );
  const panelToggle = useRef<HTMLButtonElement>(null);
  const overlay = useMediaQuery(OVERLAY);
  const narrow = useMediaQuery(NARROW);
  // The session to talk to: its main session, a built spec's build when
  // listed.
  const buildId = specFrozen(main) ? buildOf(main) : undefined;
  const lead = (buildId && sessions.find((s) => s.id === buildId)) || main;
  const barKey = childBarKey(main, lead);
  const leadLabel =
    barKey === "childOther"
      ? t("openMain", { title: titleOf(lead) })
      : t(
          lead.kind === "spec"
            ? "openSpec"
            : lead.role === "orchestrator"
              ? "openFactory"
              : "openBuild",
        );
  return (
    <ViewSection panel={panelOpen} filled={filled} hidden={hidden}>
      <div className="view-col">
        <Header
          project={projectName}
          scratch={projectScratch}
          main={{ title: titleOf(main), onOpen: () => open?.(main.id) }}
          title={session.title}
          titlePending={session.titlePending}
          spec={
            <span className="spec-mark">
              {t("specReadOnly", { ns: "common" })}
            </span>
          }
          branch={session.branch}
          repos={diff.repos}
          onOpenRepo={diff.openRepo}
          mcp={shown.mcp}
          actions={
            <div className="hdr-icons">
              <button
                ref={panelToggle}
                type="button"
                className="icon-btn"
                aria-label={t("togglePanel")}
                title={t("togglePanel")}
                aria-pressed={panelOpen}
                aria-controls={panelOpen ? PANEL_ID : undefined}
                onClick={diff.toggle}
              >
                <Icon name="panelRight" />
              </button>
              <ViewChatButton hidden={hidden} />
            </div>
          }
        />
        <div className="center-body rf-host">
          <RecapFrame
            recap={{
              text: session.recap,
              at: session.recapAt,
              pinned: Boolean(downState),
            }}
          >
            {downState && (
              <SandboxNotice
                key={`${downState}:${sandboxBusy(sandbox)}`}
                state={downState}
                busy={sandboxBusy(sandbox)}
                step={sandbox}
              />
            )}
            <OpenDiff.Provider value={diff.openDiff}>
              <Timeline
                sessionId={session.id}
                folded={shown}
                working={status === "working"}
                provider={session.provider}
                turnOpen={turnOpen}
                turnOrigin={gone ? undefined : shown.turnOrigin}
                sandboxWarm={sandbox?.state === "warm"}
                onRested={onRested}
                readOnly
                dock={
                  <FrozenBar
                    text={
                      session.endedAt
                        ? `${t("childEnded")} ${t(barKey)}`
                        : t(barKey)
                    }
                    lead={{ id: lead.id, label: leadLabel }}
                  />
                }
              />
            </OpenDiff.Provider>
          </RecapFrame>
        </div>
      </div>
      {panelOpen && (
        <ReviewPanel
          sessionId={diffSession}
          branch={session.branch}
          noRepos={session.repos.length === 0}
          {...diff.panel}
          onClose={() => diff.close(() => panelToggle.current?.focus())}
          sandboxState={sandbox?.state}
          sandboxBusy={sandboxBusy(sandbox)}
          overlay={overlay}
          narrow={narrow}
        />
      )}
    </ViewSection>
  );
}

const noSessions: readonly SessionSummary[] = [];
const NO_LINKS: SpecLinks = { superseded: false };
const NO_VERSIONS: ReadonlyMap<string, number> = new Map();
// What useRunUsage asks for: the read's state is kept under it.
const USAGE_OPTS = { turns: true };

// MainView is a main session: header, timeline, composer, terminal drawer.
function MainView({
  session,
  sessions = noSessions,
  started = noSessions,
  sandbox,
  projectName,
  projectScratch,
  toldRepos,
  EventSource,
  WebSocket,
  createEmulator,
  onStatus,
  onSeen,
  onUpdated,
  archiveAsk,
  onConfirmArchive,
  onCancelArchive,
  hidden,
  onReady,
  catalog,
  echo,
  draft,
  onDraftTaken,
  firstPending = false,
  previewAsk,
  onPreviewAskDone,
  links = NO_LINKS,
  onBuild,
  onRevise,
}: {
  // links: the specs and builds around the session (specLinks).
  links?: SpecLinks;
  // onBuild opens the new session page to build from this spec session, the
  // way picked on its Build step.
  onBuild?: (specId: string, way: BuildWay) => void;
  // onRevise opens the new session page for a revision of this built spec.
  onRevise?: (specId: string) => void;
  // archiveAsk is an archive from the sidebar that waits for the owner's
  // confirm here (what it would lose, null: not checked); undefined: none.
  // onConfirmArchive and onCancelArchive answer it.
  archiveAsk?: ArchiveCheck | null;
  onConfirmArchive?: () => void;
  onCancelArchive?: () => void;
  // echo: the first message of a session just started, shown above the log
  // before its message.user arrives.
  echo?: Echo;
  // draft: the first message of a session just started with images that
  // could not be sent, for the composer to load; onDraftTaken is told once
  // it is loaded.
  draft?: FailedDraft;
  onDraftTaken?: () => void;
  // firstPending: the session's first message is still being sent; the
  // composer takes nothing meanwhile.
  firstPending?: boolean;
  // catalog names the session's model and offers the models and modes to
  // change to; without it the model id shows, read-only.
  catalog?: AgentCatalog;
  // onSeen is told when the server took a seen mark for the session.
  onSeen?: () => void;
  // onUpdated gets the fields of an accepted rename, model or mode change
  // (and the effort such a change put back to default).
  onUpdated?: (fields: SessionPatch) => void;
  session: SessionSummary;
  // sessions: every listed session, the spec and the build around this one
  // among them.
  sessions?: readonly SessionSummary[];
  // started: the session's children. What they ask shows after its timeline,
  // the running ones in the composer's background chip.
  started?: readonly SessionSummary[];
  // sandbox is the one sandbox, as the app stream keeps it.
  sandbox?: Sandbox;
  projectName?: string;
  projectScratch?: boolean;
  // The repositories the header names (toldRepos).
  toldRepos?: readonly string[];
  EventSource?: EventSourceCtor;
  WebSocket?: WebSocketCtor;
  createEmulator?: EmulatorFactory;
  onStatus?: (status: SessionStatus) => void;
  // hidden keeps the view mounted while a page shows: the composer's draft,
  // the terminal and the stream stay as they are.
  hidden?: boolean;
  // onReady is told once the view is complete, before that paint.
  onReady?: () => void;
  // previewAsk: a signed-out preview page sent the owner here for this
  // target; the header's preview list opens with it first. onPreviewAskDone
  // is told once the list closed with it.
  previewAsk?: PreviewAsk;
  onPreviewAskDone?: () => void;
}) {
  const { t } = useTranslation("shell");
  const titleOf = useSessionTitle();
  // A sandbox that does not run ends its turns without a turn.ended in the
  // log: the session's row (Flow ends the turn there) tells the truth, the
  // stream's last status does not, nor may it overwrite the row's.
  const downState = sandbox?.state !== "warm" ? sandbox?.state : undefined;
  const down = downState !== undefined;
  const stream = useSessionStream(session.id, {
    EventSource,
    onStatus: down ? undefined : onStatus,
    sinceSeq: session.lastSeq,
  });
  const folded = useMemo(() => foldEvents(stream), [stream]);
  // A long log's end shows while the stream reads it all back; not over a
  // stream remembered read back, nor with the sandbox down (no log to read).
  const preview = useLogPreview(
    session.id,
    session.lastSeq,
    !down && !stream.restored,
    folded.ended,
    folded.readSeq,
  );
  // The same list until one of its parts changes; every event makes a new
  // folded.
  const backgroundTasks = useMemo(
    () => chipTasks(folded, down),
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [folded.backgroundTasks, folded.foregroundAgents, down],
  );
  const runningChildren = useMemo(
    () =>
      down
        ? []
        : started.filter(turnOpen).map((s) => ({
            id: s.id,
            title: titleOf(s),
            startedAt: s.turnStartedAt,
          })),
    [started, down, titleOf],
  );
  // The composer's sends the log does not hold yet (withSent).
  const sends = useSends(session.id, folded);
  // The start's echo stands above the log until its own message.user is
  // folded, the composer's at its end until theirs is (or their queue
  // entry): one bubble at any time. With the start's echo there is
  // something to show, so the timeline appears at once (ended) rather than
  // after the read-back.
  const short = shortId(session.id);
  const sentView = useMemo(
    () => shownTimeline(folded, { down, short, sends, echo }),
    [down, folded, echo, short, sends],
  );
  const shown = sentView.folded;
  // The preview as the timeline would show it: the owner's sends, the
  // preview cards, a sandbox gone down. The page is read once and never
  // hears a request settle: its waiting cards stay only while the session's
  // live status waits on the owner. An answer (here or elsewhere) moves that
  // status on and takes them out, the composer's question with them.
  const previewShown = useMemo(
    () =>
      preview &&
      shownPreview(
        shownTimeline(preview, { down, short, sends, echo }).folded,
        session.status,
      ),
    [down, preview, echo, short, sends, session.status],
  );
  // The timeline shows the preview (its rule): the composer answers and
  // waits as the preview does then.
  const previewing = previewShown !== undefined && !shown.ended;
  // A question whose turn has ended is the composer's to answer while the
  // session's status says it waits on the owner (shownPreview's rule): a log
  // that lost its question.resolved must not leave the composer answering a
  // request nobody holds, nor its card's buttons answering it. One in its
  // still-open turn is answerable whatever the status says.
  const questionAnswerable =
    (previewing ? previewShown : folded).turnOpen ||
    session.status === "question";
  const pendingQuestion = questionAnswerable
    ? previewing
      ? previewShown.pendingQuestion
      : folded.pendingQuestion
    : undefined;
  // The course's mocks and the files of the session's preview cards and
  // questions, in the header's list.
  const mocks = session.course?.mocks;
  const previewed = useMemo(
    () => previewGroups(shown.items, mocks, short),
    [shown.items, mocks, short],
  );
  // The bar follows the sidebar's clock: one truth for both.
  const schedule = shownSchedule(shown, session.scheduled);
  // While the preview shows, the read-back's status is the log's past: the
  // session's own is the present.
  const status =
    down || previewing ? session.status : (folded.status ?? session.status);
  // A turn runs: a message sent now queues. Stop and queueing follow the
  // events only, never an echo: no turn exists to stop before they say so.
  const running =
    down || previewing
      ? status === "working"
      : folded.turnOpen || status === "working";
  const send = (e: Echo, outcome: Promise<SendOutcome>) =>
    trackSend(session.id, e, outcome, running);
  // A send that failed while its composer was gone, for this one to take.
  const failedSend = sends.list.find((s) => s.failed !== undefined);
  // The composer's box, and who hears of it (ComposerFocus).
  const composerInput = useRef<HTMLTextAreaElement | null>(null);
  const boxHeard = useRef<BoxRef | null>(null);
  const composerRef = useCallback<BoxRef>((el) => {
    composerInput.current = el;
    boxHeard.current?.(el);
  }, []);
  // Counts the composer's sends: each takes the timeline to its end.
  const [sent, setSent] = useState(0);
  // An orchestrator's page shows its run, a spec session's its plan; the
  // conversation takes its place on the header's switch, on a message written
  // in the composer (owner decision), and for a unit asked for, whose call only
  // the conversation shows. A button (an answer, a go) does not switch, nor does
  // anything switch back by itself: the owner may be reading. Undefined: a
  // spec session whose log is not read back yet. One left on the conversation
  // opens on it again (talks.ts).
  const [talks, setTalks] = useState(() =>
    talksOf(session.id) ? true : session.kind === "spec" ? undefined : false,
  );
  // Where these views show what waits on the owner: the requests at the
  // run's station, the course's asks in Next. The timeline owns both.
  const [cardSlot, setCardSlot] = useState<HTMLElement | null>(null);
  // Next's is there before its place is mounted: nearly every page has it, and
  // one told of by a state would render the whole view twice as it opens.
  const [nextSlot] = useState(() => {
    const slot = document.createElement("div");
    slot.className = "moved";
    return slot;
  });
  const placeNext = useCallback(
    (el: HTMLElement | null) => el?.append(nextSlot),
    [nextSlot],
  );
  // A rename under way shows at once; a refusal puts the old title back.
  const [renaming, setRenaming] = useState<string | null>(null);
  // A rename holds one notice slot: another try takes the old failure
  // down. It goes with the view, and so does the slot the session's preview
  // opens share (its header button, timeline cards and links, the review
  // panel).
  const renameSlot = `session-rename-${session.id}`;
  // A build forked from its spec session works in that one's worktrees
  // (worksIn): the review panel reads those and opens pages from them.
  const diffSession = session.worksIn || session.id;
  const owns = useOwnedSlots(
    renameSlot,
    previewSlot(session.id),
    previewSlot(diffSession),
  );
  const rename = (title: string) => {
    clear(renameSlot);
    setRenaming(title);
    updateSession(session.id, { title }).then(
      (s) => {
        setRenaming(null);
        onUpdated?.({
          title: s.summary.title,
          titlePending: s.summary.titlePending,
        });
      },
      (err: unknown) => {
        setRenaming(null);
        // The view went (or shows another session): nobody would take it
        // down.
        if (!owns(renameSlot)) return;
        showFailure(
          renameSlot,
          `${t("renameFailed")} ${t(errorCode(err), { ns: "errors" })}`,
        );
      },
    );
  };
  const [terminalOpen, setTerminalOpen] = useState(false);
  // An archive from the sidebar that would lose work asks here.
  const asking = archiveAsk !== undefined;
  const tab = useMemo(
    () => ({
      key: `${session.id}-1`,
      projectId: session.projectId,
      sessionId: session.id,
    }),
    [session.id, session.projectId],
  );

  // The right panel's view: the diff, with the session's worktrees it needs
  // (repoIds), or the latest plan: one proposed here, or the spec a build
  // works by. When the diff reads again is
  // useDiffPanel's. The diff reads nothing while not shown; the plan is the
  // stream's.
  const [view, setView] = useState<"diff" | "plan" | null>(null);
  const plan = useMemo(() => latestPlan(shown.items), [shown.items]);
  const planShown = useMemo(() => shownPlan(shown.items), [shown.items]);
  const panelView = view === "plan" && !planShown ? null : view;
  const panelOpen = panelView === "diff";
  const planOpen = panelView === "plan";
  // The turn as the stop controls see it: a sandbox that does not run has
  // no turn open, whatever the log says. Chip and timeline get the same.
  const liveTurnOpen = !down && folded.turnOpen;
  const liveTurnOrigin = down ? undefined : folded.turnOrigin;
  const warm = sandbox?.state === "warm";
  const diff = useDiffPanel({
    sessionId: diffSession,
    sessionRepos: session.repos,
    turnOpen: folded.turnOpen,
    // Its own calls and tasks, and the sessions working in its worktrees
    // (worksIn): their edits come with no event of this log, only their
    // summary's change (published on a status change, a turn's end).
    touches: `${folded.fileTouches}|${folded.backgroundTasks.length}|${started
      .filter((s) => s.worksIn === session.id)
      .map((s) => `${s.id}:${s.status}:${s.lastActivityAt}`)
      .join(",")}`,
    viewShown: !hidden,
    terminalOpen,
    warm,
    open: panelOpen,
    show: (o) => setView(o ? "diff" : null),
  });
  const overlay = useMediaQuery(OVERLAY);
  const narrow = useMediaQuery(NARROW);
  const compact = useMediaQuery(COMPACT);
  // A ship course (a standard session's merge, release and deploy) feeds the
  // sidebar's line only: no steps, no wait line, no refusal.
  const steered =
    session.course && !session.course.ship ? session.course : undefined;
  // Its own background tasks go before a reply that asks, as in the sidebar.
  const asksOwner = session.asksOwner && session.backgroundTasks === 0;
  // Where the course stands, from the status the view shows.
  const courseSays = useMemo(
    () =>
      nowOf(
        {
          status,
          turnStartedAt: session.turnStartedAt,
          lastActivityAt: session.lastActivityAt,
          course: steered,
          kind: session.kind,
          builtBy: session.builtBy,
          revisionSentAt: session.revisionSentAt,
          asksOwner,
          openPulls: session.openPulls,
          overtaken: session.overtaken,
          backgroundTasks: down ? 0 : session.backgroundTasks,
        },
        down ? [] : started,
      ),
    [
      status,
      session.turnStartedAt,
      session.lastActivityAt,
      steered,
      session.kind,
      session.builtBy,
      session.revisionSentAt,
      asksOwner,
      session.openPulls,
      session.overtaken,
      session.backgroundTasks,
      started,
      down,
    ],
  );
  const course = steered;
  const sessionId = session.id;
  // A release of the session's that does not run yet: the owner deploys it
  // here, no agent in it. A ship course (a standard session's) has it too.
  const deploysOn = releasedIn(session) && !hidden;
  const deploys = useDeploys(session.projectId, deploysOn);
  // The wait line's messages: shown at once, as the composer's are.
  const say = useSay(sessionId, steered, !running, (e, outcome) => {
    setSent((n) => n + 1);
    send(e, outcome);
  });
  const sending = sentView.working;
  const modes = catalog?.modes;
  const modeCap = session.modeCap;
  const spec = session.kind === "spec";
  // The models that read a spec session's plan, as the catalog names them
  // for the session's model.
  const reviewers = spec
    ? catalog?.providers
        .find((p) => p.provider === session.provider)
        ?.models.find((m) => m.id === session.model)?.specReviewers
    : undefined;
  const reviewer = reviewers?.length ? formatList(reviewers) : undefined;
  // How the session was started, in its recap's meta line.
  const { ends } = useTurnEnded({
    open: folded.turnOpen,
    startedAt: folded.turnStartedAt,
  });
  const roles = useSessionRoles(session, sessions, ends);
  const way = useWayView(session, catalog, roles);
  const busy = status === "working" || status === "queued";
  // A spec session's Build step: what builds the approved plan.
  const { t: ts } = useTranslation("spec");
  const { t: tf } = useTranslation("factory");
  const frozen = specFrozen(session);
  const specState = { ...session, status };
  // A message queued or on its way, too, keeps the server from building.
  const choosing = buildWaits(specState, running || busy || sending);
  // What the course asks the owner now: its line shows last, after the
  // cards that wait, right above the composer. A frozen spec asks nothing:
  // courseSays is undefined there, and the asks that do not read it (a stale
  // check's further pass) would send a message the server refuses.
  const asked =
    course && !frozen
      ? waitOf(course, courseSays, plan, {
          idle: !running && !sending,
          sending,
          overtaken: session.overtaken,
        })
      : undefined;
  const targets = deploys.listed?.targets ?? [];
  const followed = targets.filter((d) => deploys.runs[deployKey(d)]);
  const resting = !running && !sending && !busy;
  const owed = targets.filter(
    (d) => followed.includes(d) || (resting && releasedBy(session, d)),
  );
  const deployLine =
    owed.length > 0 ? (
      <DeployLines key="deploy" targets={owed} deploys={deploys} framed />
    ) : undefined;
  // The line above deploys itself: the wait that would ask the agent goes.
  // It goes, too, once what the session released runs everywhere: the course
  // hears nothing of the owner's own deploy.
  const mine = targets.filter((d) => madeRelease(session, d));
  const allRun =
    asked?.kind === "deploy" &&
    mine.length > 0 &&
    mine.every((d) => !d.behind) &&
    (deploys.listed?.failed ?? []).every((f) =>
      targets.some((d) => d.server.id === f.server.id),
    );
  const wait =
    asked?.kind === "deploy" && (owed.length > 0 || allRun) ? undefined : asked;
  const courseNow =
    allRun && courseSays?.mode === "rest" && courseSays.step?.id === "deploy"
      ? undefined
      : courseSays;
  // The open plan the wait line decides: its card then shows no buttons.
  // Not while the preview shows: the timeline holds its after slot back.
  const planBelow =
    !previewing &&
    (wait?.kind === "plan" || wait?.kind === "recheck") &&
    plan?.open
      ? plan
      : undefined;
  const waitsAt =
    courseNow?.step && waitsAtStep(courseNow)
      ? stepKey(courseNow.step)
      : undefined;
  const orchestrator = session.role === "orchestrator";
  // What the timeline shows now: the read-back, or the log's end before it.
  const present = previewing ? previewShown : shown;
  // The log is read, as its stream says or by the timeline's own rule for one
  // that does not (onRested).
  const [rested, setRested] = useState(false);
  const onRested = useCallback(() => setRested(true), []);
  const read = shown.ended || rested;
  const ready = read || previewing;
  const versions = useMemo(
    () => (spec ? planVersions(present.items, steered) : NO_VERSIONS),
    [spec, present.items, steered],
  );
  const doc = useMemo(
    () => (spec ? specDoc(present.items, versions) : undefined),
    [spec, present.items, versions],
  );
  // A spec session opens on its plan when there is one. The preview holds
  // only the log's end: that there is none takes the whole log. A
  // plan that comes while the owner talks leaves them there, the switch says
  // it waits. A log that rests with nothing in it decides nothing: its plan
  // may only be late.
  const noDoc = shown.ended || (rested && shown.items.length > 0);
  if (talks === undefined && (doc ? ready : noDoc)) setTalks(doc === undefined);
  // Once per ask: back on the run, the owner stays there.
  const unitAsk = useRevealAsk()?.n;
  const [unitAskSeen, setUnitAskSeen] = useState<number>();
  if (orchestrator && unitAsk !== undefined && unitAskSeen !== unitAsk) {
    setUnitAskSeen(unitAsk);
    setTalks(true);
  }
  const talking = spec
    ? doc === undefined || talks !== false
    : orchestrator && talks === true;
  // One poll of the session's ports for the header, the cards and the
  // links (PreviewProvider); phones list them in the More menu.
  const previewsOn = warm && !hidden;
  const usageState = useUsageReadState(session.id, USAGE_OPTS);
  const deploysState = useDeploysReadState(session.projectId);
  const detailState = useDetailReadState(diffSession);
  const previewsState = usePreviewsReadState(session.id);
  const filled = useFilled(
    {
      // The start's echo is what a session just started has to show.
      down: down || echo !== undefined,
      kind: orchestrator ? "orchestrator" : spec ? "spec" : "standard",
      log: { ended: read, previewing },
      // A spec left on the conversation knows its page at mount, but not yet
      // whether it has a plan: the header's switch would come in late.
      decided:
        (talks !== undefined && (!spec || doc !== undefined || noDoc)) ||
        rested,
      usage: orchestrator ? usageState : undefined,
      deploys: deploysOn ? deploysState : undefined,
      detail: detailState,
      previews: previewsOn ? previewsState : undefined,
    },
    onReady,
  );
  // A view stands beside the conversation: the switch leads between them.
  const paged = orchestrator || doc !== undefined;
  // The page shown is kept for the next view of the session, once there is a
  // choice and it is made: not for a spec session without a plan, or with its
  // log still being read. A plan that comes while the conversation shows does
  // not pull the owner back, and a session left that way opens on the
  // conversation again (owner decision). What was kept outlasts a view left
  // before its plan is read.
  const settled = paged && talks !== undefined;
  useEffect(() => {
    if (settled) setTalksOf(sessionId, talking);
  }, [settled, sessionId, talking]);
  const shownKey = doc?.plan.key;
  const specPlans = useMemo<SpecPlansView | null>(
    () =>
      spec ? { versions, shown: shownKey, open: () => setTalks(false) } : null,
    [spec, versions, shownKey],
  );
  // The panel's toggles, or on phones the menu holding both: the focus goes
  // back to the shown view's toggle when the panel closes.
  const panelToggle = useRef<HTMLButtonElement>(null);
  const planToggle = useRef<HTMLButtonElement>(null);
  const togglePlan = () => {
    diff.forget();
    setView(planOpen || !planShown ? null : "plan");
  };
  const closePanel = () =>
    diff.close(() =>
      (planOpen && !compact ? planToggle : panelToggle).current?.focus(),
    );

  const recap: Recap = {
    text: session.recap,
    at: session.recapAt,
    pinned: Boolean(downState),
    // The factory view's stations show the way; its roles fold out
    // of the Summary card (FactoryHost).
    way: orchestrator ? undefined : way,
  };
  const sandboxNotice = downState ? (
    <SandboxNotice
      key={`${downState}:${sandboxBusy(sandbox)}`}
      state={downState}
      busy={sandboxBusy(sandbox)}
      step={sandbox}
    />
  ) : undefined;
  const waitLine =
    course && wait ? (
      <WaitLine
        key="wait"
        kind={wait.kind}
        sessionId={sessionId}
        course={course}
        repo={wait.repo}
        offer={wait.offer}
        plan={planBelow}
        modes={modes}
        modeCap={modeCap}
        say={say}
        spec={spec}
        reviewer={reviewer}
        busy={busy || sending}
        bare={orchestrator || (spec && !talking)}
      />
    ) : undefined;
  const choose = choosing ? (
    <BuildChoice key="choose" onStart={(way) => onBuild?.(sessionId, way)} />
  ) : undefined;
  const childRequests = !down ? (
    <ChildRequests
      key="children"
      sessions={started}
      catalog={catalog}
      EventSource={EventSource}
    />
  ) : undefined;
  const refusal = steered && refused(steered, session.overtaken) && (
    <RefusalCard
      key="refusal"
      sessionId={session.id}
      course={steered}
      say={say}
    />
  );
  const nextAsks = Boolean(
    waitLine ||
    deployLine ||
    refusal ||
    choose ||
    (!down && started.some((s) => sectionOf(s) === "needs")),
  );
  const sideNext = (() => {
    const nodes: ReactNode[] = [];
    // In the conversation it stands above the thread.
    if (sandboxNotice && !talking) nodes.push(sandboxNotice);
    if (nextAsks)
      nodes.push(<div key="asks" className="moved" ref={placeNext} />);
    if (planBelow && orchestrator)
      nodes.push(
        <PlanPeek
          key={`plan:${planBelow.key}`}
          label={tf("showPlan")}
          plan={planBelow}
          sessionId={sessionId}
          modes={modes}
          modeCap={modeCap}
        />,
      );
    return nodes.length > 0 ? <>{nodes}</> : undefined;
  })();
  const planWait =
    wait?.kind === "plan" ||
    wait?.kind === "recheck" ||
    (course !== undefined && course.steps.some((s) => s.id === "plan"));
  // The agent asks something a card in the timeline holds.
  const cardAsks =
    status === "question" ||
    status === "approval" ||
    (status === "plan" && !planWait);
  const planAsks = planBelow !== undefined || choosing;
  // In the header, so it never scrolls away; phones have it on a row of its
  // own, the title keeps the header there.
  const viewSwitch = spec
    ? paged && (
        <Segment
          size="sm"
          label={ts("view")}
          options={[
            ["spec", ts("viewSpec")],
            ["conversation", ts("conversation")],
          ]}
          value={talking ? "conversation" : "spec"}
          mark={
            talking && planAsks
              ? { option: "spec", label: ts("waits") }
              : !talking && cardAsks && !sending
                ? { option: "conversation", label: ts("waits") }
                : undefined
          }
          onChange={(v) => setTalks(v === "conversation")}
        />
      )
    : orchestrator && (
        <Segment
          size="sm"
          label={tf("view")}
          options={[
            ["factory", tf("viewFactory")],
            ["conversation", tf("conversation")],
          ]}
          value={talking ? "conversation" : "factory"}
          onChange={(v) => setTalks(v === "conversation")}
        />
      );
  const composerSlot = (
    <>
      {schedule && (
        <div className="dock-in">
          <ScheduleBar items={schedule} />
        </div>
      )}
      {frozen ? (
        <FrozenBar
          text={t(links.superseded ? "frozenSuperseded" : "frozenBuilt")}
          lead={
            links.buildId
              ? {
                  id: links.buildId,
                  label: t(
                    links.build?.role === "orchestrator"
                      ? "openFactory"
                      : "openBuild",
                  ),
                }
              : undefined
          }
          revisionId={links.openRevision?.id}
          sessionId={session.id}
          running={running}
          turnStartedAt={folded.turnStartedAt}
          onRevise={
            onRevise && links.buildId ? () => onRevise(sessionId) : undefined
          }
        />
      ) : (
        <Composer
          sessionId={session.id}
          project={{ id: session.projectId, name: projectName }}
          provider={session.provider}
          role={session.role}
          kind={session.kind}
          specPage={spec && !talking}
          composition={session.composition}
          model={session.model}
          effort={session.effort}
          mode={session.mode}
          modeCap={session.modeCap}
          fromSpec={session.fromSpec}
          catalog={catalog}
          queue={folded.queue}
          toolSince={oldestCommandStart(folded.runningTools)}
          questionId={pendingQuestion?.request.requestId}
          waiting={
            status === "approval" || status === "question" || status === "plan"
          }
          inputRef={composerRef}
          onUpdated={onUpdated}
          onSend={send}
          onSending={() => {
            setSent((n) => n + 1);
            setTalks(true);
          }}
          failedSend={
            failedSend?.failed && {
              messageId: failedSend.messageId,
              text: failedSend.text,
              error: failedSend.failed,
              shell: failedSend.shell,
              questionId: failedSend.questionId,
              items: failedSend.items,
            }
          }
          onSendLost={(lost) => keepFailed(session.id, lost)}
          landed={(id) => landedIn(folded, id)}
          kept={keptDrafts.get(session.id)}
          onKept={(d) => keepDraft(session.id, d)}
          initialDraft={draft}
          onDraftTaken={onDraftTaken}
          firstPending={firstPending}
          onFailedTaken={(id) => takeFailed(session.id, id)}
          status={
            // An approved spec at rest waits on the Build
            // step's choice, which says so itself: "nobody"
            // here would contradict it. The page's pill says it
            // while the page shows.
            spec &&
            talking &&
            !(session.specApprovedAt && !courseNow) &&
            steered ? (
              <WaitingOn now={courseNow} go={steered.go} />
            ) : undefined
          }
          running={running}
          background={!down && folded.lateWork}
          shellRunning={shown.shellRunning}
          context={folded.context}
          compactions={folded.compactions}
          compactedNow={folded.compactedNow}
          backgroundTasks={backgroundTasks}
          runningChildren={runningChildren}
          turnOpen={liveTurnOpen}
          turnOrigin={liveTurnOrigin}
          turnFrom={down ? undefined : folded.turnFrom}
          usageTurn={{
            open: folded.turnOpen,
            startedAt: folded.turnStartedAt,
            // No running turn shows while the host is gone.
            work: down ? undefined : folded.turnWork,
          }}
        />
      )}
    </>
  );
  const dockSlot = (
    <>
      {steered && !session.overtaken?.merge && (
        <div className="dock-in">
          <RefusalCard sessionId={session.id} course={steered} say={say} />
        </div>
      )}
      {composerSlot}
    </>
  );
  const afterSlot = (
    <>
      {waitLine}
      {deployLine}
      {orchestrator && refusal}
      {choose}
      {childRequests}
    </>
  );
  // The orchestrator's word has a place for the cards that wait there. A plan the wait line decides stands
  // in Next.
  const cardsAsked =
    orchestrator &&
    waitingItems(present.status, present.items).some(
      (i) => i.type !== "plan" || !planBelow,
    );
  const factoryCards = cardsAsked ? (
    <div className="moved" ref={setCardSlot} />
  ) : undefined;
  const conversation = (
    <OpenDiff.Provider value={diff.openDiff}>
      <Timeline
        sessionId={session.id}
        folded={shown}
        working={status === "working" || sentView.working}
        provider={session.provider}
        turnOpen={liveTurnOpen}
        turnOrigin={liveTurnOrigin}
        sandboxWarm={warm}
        onRested={onRested}
        modes={catalog?.modes}
        modeCap={session.modeCap}
        pinAt={sent}
        preview={previewShown}
        waitsAt={waitsAt}
        rests={frozen}
        plain={!spec}
        planBelow={planBelow !== undefined}
        questionBare={!questionAnswerable}
        onAnswerInComposer={(requestId) => {
          // The box takes the focus; text already typed in it is
          // the answer, sent as the composer would send it. Only
          // for the question the composer answers: another card's
          // click would send the text to the wrong question.
          const box = composerInput.current;
          box?.focus();
          if (
            box &&
            box.value.trim() !== "" &&
            requestId === pendingQuestion?.request.requestId
          )
            box.form?.requestSubmit();
        }}
        after={afterSlot}
        dock={orchestrator || spec ? undefined : dockSlot}
        cardSlot={orchestrator ? (talking ? null : cardSlot) : undefined}
        afterSlot={
          orchestrator || spec
            ? nextAsks && !talking
              ? nextSlot
              : null
            : undefined
        }
      />
    </OpenDiff.Provider>
  );

  return (
    <ViewPreviews
      sessionId={session.id}
      enabled={previewsOn}
      ask={filled ? previewAsk : undefined}
      onAskDone={onPreviewAskDone}
    >
      <ViewSection panel={panelView !== null} filled={filled} hidden={hidden}>
        <MarkSeen
          sessionId={session.id}
          // With the sandbox down the stream delivers nothing: the row's
          // mirrored last seq is all there is to see (a turn cut off by the
          // stop).
          lastSeq={
            down
              ? Math.max(stream.lastSeq, session.lastSeq ?? 0)
              : stream.lastSeq
          }
          unseen={session.unseen}
          shown={!hidden && filled}
          onSeen={onSeen}
        />
        <ComposerFocus
          input={composerInput}
          heardRef={boxHeard}
          shown={!hidden}
          filled={filled}
          talking={talking}
        />
        <div className="view-col">
          <Header
            project={projectName}
            scratch={projectScratch}
            repo={toldRepos?.length === 1 ? toldRepos[0] : undefined}
            title={renaming ?? session.title}
            titlePending={renaming === null && session.titlePending}
            onRename={renaming === null ? rename : undefined}
            // The page beside the conversation says both itself; a spec
            // has one once its log says so.
            spec={
              paged || (spec && !filled) ? undefined : (
                <SpecMark session={session} links={links} />
              )
            }
            branch={session.branch}
            branchChip={!paged && (!spec || filled)}
            repos={diff.repos}
            onOpenRepo={diff.openRepo}
            mcp={shown.mcp}
            actions={
              <>
                {!compact && viewSwitch}
                {!compact && (
                  <PreviewButton
                    sessionId={session.id}
                    sandboxWarm={warm}
                    shown={!hidden}
                    groups={previewed}
                  />
                )}
                <div className="hdr-icons">
                  {!compact && (
                    <button
                      ref={planToggle}
                      type="button"
                      className="icon-btn"
                      aria-label={t("togglePlan")}
                      title={planShown ? t("togglePlan") : t("noPlan")}
                      aria-pressed={planOpen}
                      aria-controls={planOpen ? PANEL_ID : undefined}
                      disabled={!planShown}
                      onClick={togglePlan}
                    >
                      <Icon name="map" />
                    </button>
                  )}
                  <TerminalToggle
                    pressed={terminalOpen}
                    onToggle={() => setTerminalOpen((o) => !o)}
                  />
                  {compact ? (
                    <MoreMenu
                      buttonRef={panelToggle}
                      panelOpen={panelOpen}
                      onTogglePanel={diff.toggle}
                      planOpen={planOpen}
                      hasPlan={planShown !== undefined}
                      onTogglePlan={togglePlan}
                      sessionId={session.id}
                      previewsOn={previewsOn}
                      groups={previewed}
                    />
                  ) : (
                    <button
                      ref={panelToggle}
                      type="button"
                      className="icon-btn"
                      aria-label={t("togglePanel")}
                      title={t("togglePanel")}
                      aria-pressed={panelOpen}
                      aria-controls={panelOpen ? PANEL_ID : undefined}
                      onClick={diff.toggle}
                    >
                      <Icon name="panelRight" />
                    </button>
                  )}
                  <ViewChatButton hidden={hidden} />
                </div>
              </>
            }
          />
          <ViewAskNotice sessionId={session.id} shown={!hidden} />
          {asking && onConfirmArchive && onCancelArchive && (
            <ArchiveConfirm
              title={titleOf(session)}
              check={archiveAsk}
              noRepos={session.repos.length === 0}
              onConfirm={onConfirmArchive}
              onCancel={onCancelArchive}
            />
          )}
          <div
            className={
              orchestrator || spec ? "center-body" : "center-body rf-host"
            }
          >
            {orchestrator ? (
              <FactoryHost
                session={session}
                sessions={sessions}
                started={started}
                projectName={projectName}
                catalog={catalog}
                roles={roles}
                now={courseNow}
                recap={recap}
                asks={cardAsks}
                sending={sending}
                folded={folded}
                shown={present}
                next={sideNext}
                cards={factoryCards}
                ready={ready && filled}
                talking={talking}
                conversation={
                  <>
                    {talking && sandboxNotice}
                    {conversation}
                  </>
                }
                composer={composerSlot}
                bar={compact && viewSwitch}
                onTalk={() => setTalks(true)}
              />
            ) : spec ? (
              <SpecView
                session={session}
                sessions={sessions}
                links={links}
                projectName={projectName}
                catalog={catalog}
                course={steered}
                doc={doc}
                recap={recap}
                next={sideNext}
                waits={planAsks || courseNow?.mode === "you"}
                asks={cardAsks}
                stopped={status === "failed" || courseNow?.mode === "rest"}
                works={sending || (!planAsks && !cardAsks && (running || busy))}
                talking={talking}
                bar={compact && viewSwitch}
                onTalk={() => setTalks(true)}
                conversation={
                  <SpecPlans.Provider value={specPlans}>
                    {talking && sandboxNotice}
                    {conversation}
                  </SpecPlans.Provider>
                }
                composer={composerSlot}
              />
            ) : (
              <RecapFrame recap={recap}>
                {sandboxNotice}
                {conversation}
              </RecapFrame>
            )}
            <TerminalDrawer
              tab={tab}
              open={terminalOpen}
              onClose={() => setTerminalOpen(false)}
              WebSocket={WebSocket}
              createEmulator={createEmulator}
            />
          </div>
        </div>
        {planOpen && planShown && (
          <PlanPanel
            plan={planShown}
            onClose={closePanel}
            overlay={overlay}
            narrow={narrow}
          />
        )}
        {panelOpen && (
          <ReviewPanel
            sessionId={diffSession}
            previewsOf={session.id}
            branch={session.branch}
            noRepos={session.repos.length === 0}
            {...diff.panel}
            onClose={closePanel}
            sandboxState={sandbox?.state}
            sandboxBusy={sandboxBusy(sandbox)}
            overlay={overlay}
            narrow={narrow}
          />
        )}
      </ViewSection>
    </ViewPreviews>
  );
}

const ChildBody = memo(ChildView);
const MainBody = memo(MainView);

// oldestCommandStart gives the earliest startedAt among the running shell
// commands (kind bash), undefined if none has one. A waiting plan or question
// call, a subagent or an MCP or web call is no command the interrupt would
// kill.
function oldestCommandStart(
  tools?: readonly { kind: string; startedAt?: string }[],
): string | undefined {
  let oldest: string | undefined;
  for (const tool of tools ?? []) {
    if (tool.kind !== "bash" || !tool.startedAt) continue;
    if (
      oldest === undefined ||
      Date.parse(tool.startedAt) < Date.parse(oldest)
    ) {
      oldest = tool.startedAt;
    }
  }
  return oldest;
}

// OVERLAY: up to this width the review panel lies over the session.
const OVERLAY = "(max-width: 1180px)";
// COMPACT: phones, where the diff panel and plan toggles share one menu
// (shell.css hides the sandbox and repos chips at the same width).
const COMPACT = "(max-width: 420px)";
