import {
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
  type ReactNode,
  type RefObject,
} from "react";
import { useTranslation } from "react-i18next";

import {
  archiveSession,
  errorCode,
  getSession,
  sandboxBusy,
  sandboxStale,
  sandboxStartable,
  updateSession,
  type EventSourceCtor,
} from "../api";
import { checkArchive } from "../api/client";
import type {
  AgentCatalog,
  ArchiveCheck,
  ErrorCode,
  Sandbox,
  SandboxState,
  SessionStatus,
  SessionSummary,
  Worktree,
} from "../api/types.gen";
import { Composer } from "../composer";
import { PANEL_ID, ReviewPanel } from "../panel";
import { formatNumber } from "../i18n/format";
import {
  PreviewAskNotice,
  PreviewButton,
  PreviewPopup,
  PreviewProvider,
  shortId,
  usePreviewSession,
  usePreviewTargets,
  type PreviewAsk,
  type PreviewFile,
} from "../preview";
import { useColdRequests } from "../preview/PreviewButton";
import { PreviewRequestsDialog } from "../preview/PreviewRequests";
import type { SessionPatch } from "../sidebar";
import { needsConfirm, wouldLose } from "../sidebar/useSessionActions";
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
  useSessionStream,
} from "../timeline";
import {
  previewFiles,
  shownSchedule,
  withPreviews,
  type UserItem,
} from "../timeline/fold";
import { Header, type RepoEntry } from "./Header";
import { Icon } from "./Icon";
import { useMarkSeen } from "./useMarkSeen";
import { useMenu } from "./useMenu";
import { NARROW, useMediaQuery } from "./useMediaQuery";
import { useSandboxStep } from "./sandboxStep";
import { useSandboxStart } from "./useSandboxStart";

// SandboxNotice stands in for a session's history while its sandbox does not
// run: the log lives in the sandbox, so the timeline stays empty until it
// starts. Start is the Settings page's start; the state that follows comes
// from the app stream. Mount it with key={state}: a new state ends "starting".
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
  const { starting, failed, start } = useSandboxStart();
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
// files and unpushed commits, then the other files of the session folder;
// null: the sandbox is stopped and nothing could be checked.
function ArchiveLoss({ check }: { check: ArchiveCheck | null }) {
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
    key: "archiveChangedFiles" | "archiveUnpushedCommits" | "archiveStrayFiles",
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
      repo: r.repo.split("/").pop() ?? r.repo,
      parts: parts.join(", "),
    });
  });
  if (check.strayFiles > 0) {
    lines.push(count("archiveStrayFiles", check.strayFiles));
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
// would lose (check), a failure of the last try, Archive and Cancel. A
// session view that cannot render shows it too, so the session can still go.
export function ArchiveConfirm({
  title,
  check,
  failed = null,
  archiving = false,
  onConfirm,
  onCancel,
}: {
  title: string;
  check: ArchiveCheck | null;
  failed?: ErrorCode | null;
  archiving?: boolean;
  onConfirm: () => void;
  onCancel: () => void;
}) {
  const { t } = useTranslation("shell");
  return (
    <div
      className="confirm hdr-confirm"
      role="alertdialog"
      aria-label={t("archive")}
    >
      {t("confirmArchive", { title })}
      <ArchiveLoss check={check} />
      {failed && (
        <p className="hdr-confirm-err" role="alert">
          {t(failed, { ns: "errors" })}
        </p>
      )}
      <div className="row-inline">
        <button
          type="button"
          className="btn sm danger"
          disabled={archiving}
          onClick={onConfirm}
        >
          {archiving ? t("archiving") : t("confirmArchiveAction")}
        </button>
        <button
          type="button"
          className="btn sm ghost"
          disabled={archiving}
          onClick={onCancel}
        >
          {t("cancel")}
        </button>
      </div>
    </div>
  );
}

// MoreMenu holds the diff panel toggle, the Preview list (while there is
// something to open: previews) and Archive on phones (COMPACT), so the
// session title keeps its room in the header. Choosing an item closes the
// menu and puts the focus back on its button; Up and Down move, Escape
// closes. Preview opens its list under the same button. While the sandbox
// does not run, a preview log with requests puts Requests there instead.
function MoreMenu({
  buttonRef,
  panelOpen,
  onTogglePanel,
  onArchive,
  sessionId,
  previewsOn,
  coldOn,
  files,
}: {
  buttonRef: RefObject<HTMLButtonElement | null>;
  panelOpen: boolean;
  onTogglePanel: () => void;
  onArchive: () => void;
  sessionId: string;
  // previewsOn: the session's ports are read (shared poll).
  previewsOn: boolean;
  // coldOn: the session is shown and its sandbox does not run.
  coldOn: boolean;
  files: PreviewFile[];
}) {
  const { t } = useTranslation("shell");
  const { open, setOpen, wrap, menu, onKeyDown } = useMenu({ buttonRef });
  const previews = usePreviewTargets(sessionId, previewsOn, files);
  const coldRequests = useColdRequests(sessionId, coldOn);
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
          {previews && (
            <button
              type="button"
              className="opt"
              role="menuitem"
              aria-haspopup="menu"
              onClick={() => {
                setOpen(false);
                setPreviewOpen(true);
              }}
            >
              <Icon name="external" />
              <span className="grow">{t("menuItem", { ns: "preview" })}</span>
            </button>
          )}
          {!previews && coldRequests && pv && (
            <button
              type="button"
              className="opt"
              role="menuitem"
              onClick={() => choose(pv.openRequests)}
            >
              <Icon name="list" />
              <span className="grow">
                {t("requestsTitle", { ns: "preview" })}
              </span>
            </button>
          )}
          <button
            type="button"
            className="opt"
            role="menuitem"
            onClick={() => choose(onArchive)}
          >
            <Icon name="archive" />
            <span className="grow">{t("archive")}</span>
          </button>
        </div>
      )}
    </div>
  );
}

// Echo is the first message of a session just started, as sent: shown at the
// top until its message.user arrives (messageId is the start's client id,
// which that event carries).
export type Echo = { messageId: string; text: string; ts: string };

// SessionView is one session: header, timeline, composer, terminal drawer.
// Mount it with key={session.id}: a switch starts a fresh stream.
export function SessionView({
  session,
  sandbox,
  projectName,
  EventSource,
  WebSocket,
  createEmulator,
  onStatus,
  onSeen,
  onUpdated,
  onArchived,
  archiveAsk,
  onConfirmArchive,
  onCancelArchive,
  nav,
  hidden,
  catalog,
  echo,
  previewAsk,
  onPreviewAskDone,
}: {
  // archiveAsk is an archive from the sidebar that waits for the owner's
  // confirm here (what it would lose, null: not checked); undefined: none.
  // onConfirmArchive and onCancelArchive answer it.
  archiveAsk?: ArchiveCheck | null;
  onConfirmArchive?: () => void;
  onCancelArchive?: () => void;
  // echo: the first message of a session just started, shown before its
  // message.user arrives.
  echo?: Echo;
  // catalog names the session's model and offers the models and modes to
  // change to; without it the model id shows, read-only.
  catalog?: AgentCatalog;
  // onSeen is told when the server took a seen mark for the session.
  onSeen?: () => void;
  // onUpdated gets the fields of an accepted rename, model or mode change.
  onUpdated?: (fields: SessionPatch) => void;
  session: SessionSummary;
  // sandbox is the one sandbox, as the app stream keeps it.
  sandbox?: Sandbox;
  projectName?: string;
  EventSource?: EventSourceCtor;
  WebSocket?: WebSocketCtor;
  createEmulator?: EmulatorFactory;
  onStatus?: (status: SessionStatus) => void;
  // onArchived is told once the session is archived (or found gone).
  onArchived?: () => void;
  // nav is the header's Projects and Settings buttons, after the toggles.
  nav?: ReactNode;
  // hidden keeps the view mounted while a page shows: the composer's draft,
  // the terminal and the stream stay as they are.
  hidden?: boolean;
  // previewAsk: a signed-out preview page sent the owner here for this
  // target; the header's preview list opens with it first. onPreviewAskDone
  // is told once the list closed with it.
  previewAsk?: PreviewAsk;
  onPreviewAskDone?: () => void;
}) {
  const { t } = useTranslation("shell");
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
  // Down, the agent process went with the sandbox: its tasks run no more.
  // An echo stands at the top until its own message.user is folded, one
  // bubble at any time; while it does there is something to show, so the
  // timeline appears at once (ended) rather than after the read-back.
  // The agent's preview addresses get their card below its text: the
  // session's short id names its preview hosts, the log does not know it.
  const short = shortId(session.id);
  const shown = useMemo(() => {
    const base = withPreviews(down ? hostGone(folded) : folded, short);
    if (!echo) return base;
    const prefix = `msg:${echo.messageId}:`;
    if (folded.items.some((i) => i.type === "user" && i.key.startsWith(prefix)))
      return base;
    const item: UserItem = {
      type: "user",
      key: `echo:${echo.messageId}`,
      text: echo.text,
      ts: echo.ts,
      origin: "user",
    };
    return { ...base, ended: true, items: [item, ...base.items] };
  }, [down, folded, echo, short]);
  // The files of the session's preview cards, in the header's list.
  const files = useMemo(() => previewFiles(shown.items), [shown.items]);
  // The bar follows the sidebar's clock: one truth for both.
  const schedule = shownSchedule(shown, session.scheduled);
  const status = down ? session.status : (folded.status ?? session.status);
  useMarkSeen({
    sessionId: session.id,
    // With the sandbox down the stream delivers nothing: the row's mirrored
    // last seq is all there is to see (a turn cut off by the stop).
    lastSeq: down
      ? Math.max(stream.lastSeq, session.lastSeq ?? 0)
      : stream.lastSeq,
    unseen: session.unseen,
    shown: !hidden,
    onSeen,
  });
  const composerInput = useRef<HTMLTextAreaElement>(null);
  // A rename under way shows at once; a refusal puts the old title back.
  const [renaming, setRenaming] = useState<string | null>(null);
  const [renameError, setRenameError] = useState<ErrorCode | null>(null);
  const rename = (title: string) => {
    setRenaming(title);
    setRenameError(null);
    updateSession(session.id, { title }).then(
      (s) => {
        setRenaming(null);
        onUpdated?.({ title: s.summary.title });
      },
      (err: unknown) => {
        setRenaming(null);
        setRenameError(errorCode(err));
      },
    );
  };
  const [terminalOpen, setTerminalOpen] = useState(false);
  // The header's archive: asked here only when it would lose work (ask
  // holds what), sent at once otherwise.
  const [ask, setAsk] = useState<{ check: ArchiveCheck | null } | null>(null);
  const [checking, setChecking] = useState(false);
  const [archiving, setArchiving] = useState(false);
  const [failed, setFailed] = useState<ErrorCode | null>(null);
  const asking = ask !== null || archiveAsk !== undefined;
  const shownCheck = ask !== null ? ask.check : (archiveAsk ?? null);
  // archive sends the archive; drop confirms the loss shown. A refusal that
  // names a loss (the agent wrote since the check) asks with it.
  const archive = (drop: boolean, check: ArchiveCheck | null) => {
    setArchiving(true);
    setFailed(null);
    archiveSession(session.id, drop).then(
      () => onArchived?.(),
      (err: unknown) => {
        const code = errorCode(err);
        if (code === "not_found") {
          onArchived?.();
          return;
        }
        setArchiving(false);
        const lose = wouldLose(err);
        if (lose !== undefined) {
          setAsk({ check: lose });
          return;
        }
        setAsk({ check });
        setFailed(code);
      },
    );
  };
  const toggleAsking = () => {
    setFailed(null);
    if (asking) {
      setAsk(null);
      if (archiveAsk !== undefined) onCancelArchive?.();
      return;
    }
    setChecking(true);
    checkArchive(session.id).then(
      (check) => {
        setChecking(false);
        if (needsConfirm(check)) setAsk({ check });
        else archive(false, check);
      },
      // A failed check is an error, not a stopped sandbox: nothing is
      // archived.
      (err: unknown) => {
        setChecking(false);
        setFailed(errorCode(err));
      },
    );
  };
  const confirmArchive = () => {
    if (ask === null) {
      onConfirmArchive?.();
      return;
    }
    archive(needsConfirm(ask.check), ask.check);
  };
  const cancelArchive = () => {
    setFailed(null);
    if (ask !== null) setAsk(null);
    else onCancelArchive?.();
  };
  const tab = useMemo(
    () => ({
      key: `${session.id}-1`,
      projectId: session.projectId,
      sessionId: session.id,
    }),
    [session.id, session.projectId],
  );

  // The review panel and the session's worktrees it needs (repoIds). rev
  // asks for both again: the refresh button, a turn's end, the sandbox
  // coming up. The panel reads nothing while closed.
  const [panelOpen, setPanelOpen] = useState(false);
  const [diffRepo, setDiffRepo] = useState<string | undefined>();
  const [rev, setRev] = useState(0);
  const refresh = useCallback(() => setRev((r) => r + 1), []);
  const turnOpen = folded.turnOpen;
  const wasOpen = useRef(turnOpen);
  useEffect(() => {
    if (wasOpen.current && !turnOpen) refresh();
    wasOpen.current = turnOpen;
  }, [turnOpen, refresh]);
  const warm = sandbox?.state === "warm";
  const wasWarm = useRef(warm);
  useEffect(() => {
    if (warm && !wasWarm.current) refresh();
    wasWarm.current = warm;
  }, [warm, refresh]);
  const detail = useSessionDetail(session.id, rev);
  const overlay = useMediaQuery(OVERLAY);
  const narrow = useMediaQuery(NARROW);
  const compact = useMediaQuery(COMPACT);
  // One poll of the session's ports for the header, the cards and the
  // links (PreviewProvider); phones list them in the More menu.
  const previewsOn = warm && !hidden;
  // The panel's toggle, or on phones the menu holding it: the focus goes back
  // there when the panel closes.
  const panelToggle = useRef<HTMLButtonElement>(null);
  const togglePanel = () => {
    if (!panelOpen) refresh();
    setPanelOpen((o) => !o);
  };
  const openRepo = (repoId: string) => {
    setDiffRepo(repoId);
    if (!panelOpen) refresh();
    setPanelOpen(true);
  };
  const closePanel = () => {
    setPanelOpen(false);
    panelToggle.current?.focus();
  };
  const repos: RepoEntry[] = detail.worktrees
    ? detail.worktrees.map((w) => ({
        repoId: w.repoId,
        name: w.repo,
        added: w.added,
        removed: w.removed,
        path: w.path,
      }))
    : session.repos.map((name) => ({ name }));

  return (
    <PreviewProvider
      sessionId={session.id}
      enabled={previewsOn}
      ask={previewAsk}
      onAskDone={onPreviewAskDone}
    >
      <section
        className={
          panelOpen ? "view session-view panel-open" : "view session-view"
        }
        aria-label={t("session")}
        hidden={hidden}
      >
        <div className="view-col">
          <Header
            project={projectName}
            title={renaming ?? session.title}
            onRename={renaming === null ? rename : undefined}
            branch={session.branch}
            sandbox={sandbox?.state}
            sandboxBusy={sandboxBusy(sandbox)}
            sandboxStep={sandbox?.step}
            sandboxStepRepo={sandbox?.stepRepo}
            repos={repos}
            onOpenRepo={openRepo}
            actions={
              <>
                <TerminalToggle
                  pressed={terminalOpen}
                  onToggle={() => setTerminalOpen((o) => !o)}
                />
                {compact ? (
                  <MoreMenu
                    buttonRef={panelToggle}
                    panelOpen={panelOpen}
                    onTogglePanel={togglePanel}
                    onArchive={toggleAsking}
                    sessionId={session.id}
                    previewsOn={previewsOn}
                    coldOn={!warm && !hidden}
                    files={files}
                  />
                ) : (
                  <>
                    <PreviewButton
                      sessionId={session.id}
                      sandboxWarm={warm}
                      shown={!hidden}
                      files={files}
                    />
                    <button
                      ref={panelToggle}
                      type="button"
                      className="icon-btn"
                      aria-label={t("togglePanel")}
                      title={t("togglePanel")}
                      aria-pressed={panelOpen}
                      aria-controls={panelOpen ? PANEL_ID : undefined}
                      onClick={togglePanel}
                    >
                      <Icon name="panelRight" />
                    </button>
                    <button
                      type="button"
                      className="icon-btn"
                      aria-label={t("archive")}
                      title={t("archive")}
                      aria-expanded={asking}
                      aria-busy={checking || undefined}
                      disabled={checking}
                      onClick={toggleAsking}
                    >
                      <Icon name="archive" />
                    </button>
                  </>
                )}
                {nav}
              </>
            }
          />
          <PreviewAskNotice sessionId={session.id} />
          <PreviewRequestsDialog sessionId={session.id} />
          {renameError && (
            <div className="confirm hdr-confirm" role="alert">
              {t("renameFailed")} {t(renameError, { ns: "errors" })}
              <div className="row-inline">
                <button
                  type="button"
                  className="btn sm ghost"
                  onClick={() => setRenameError(null)}
                >
                  {t("dismiss")}
                </button>
              </div>
            </div>
          )}
          {failed && !asking && (
            <div className="confirm hdr-confirm" role="alert">
              {t("archiveCheckFailed")} {t(failed, { ns: "errors" })}
              <div className="row-inline">
                <button
                  type="button"
                  className="btn sm ghost"
                  onClick={() => setFailed(null)}
                >
                  {t("dismiss")}
                </button>
              </div>
            </div>
          )}
          {asking && (
            <ArchiveConfirm
              title={session.title}
              check={shownCheck}
              failed={failed}
              archiving={archiving}
              onConfirm={confirmArchive}
              onCancel={cancelArchive}
            />
          )}
          <div className="center-body">
            {downState && (
              <SandboxNotice
                key={`${downState}:${sandboxBusy(sandbox)}`}
                state={downState}
                busy={sandboxBusy(sandbox)}
                step={sandbox}
              />
            )}
            <Timeline
              sessionId={session.id}
              folded={shown}
              working={status === "working"}
              provider={session.provider}
              modes={catalog?.modes}
              modeCap={session.modeCap}
              mode={session.mode}
              role={session.role}
              onAnswerInComposer={() => composerInput.current?.focus()}
              dock={
                <>
                  {schedule && (
                    <div className="dock-in">
                      <ScheduleBar items={schedule} />
                    </div>
                  )}
                  <Composer
                    sessionId={session.id}
                    provider={session.provider}
                    role={session.role}
                    model={session.model}
                    effort={session.effort}
                    mode={session.mode}
                    modeCap={session.modeCap}
                    catalog={catalog}
                    projectName={projectName}
                    queue={folded.queue}
                    toolSince={oldestCommandStart(folded.runningTools)}
                    questionId={folded.pendingQuestion?.request.requestId}
                    inputRef={composerInput}
                    onUpdated={onUpdated}
                    running={
                      down
                        ? status === "working"
                        : folded.turnOpen || status === "working"
                    }
                    background={!down && folded.lateWork}
                    shellRunning={shown.shellRunning}
                  />
                </>
              }
            />
            <TerminalDrawer
              tab={tab}
              open={terminalOpen}
              onClose={() => setTerminalOpen(false)}
              WebSocket={WebSocket}
              createEmulator={createEmulator}
            />
          </div>
        </div>
        {panelOpen && (
          <ReviewPanel
            sessionId={session.id}
            branch={session.branch}
            worktrees={detail.worktrees}
            worktreesError={detail.worktrees ? undefined : detail.error}
            repoId={diffRepo}
            onRepo={setDiffRepo}
            rev={rev}
            onRefresh={refresh}
            onClose={closePanel}
            sandboxState={sandbox?.state}
            sandboxBusy={sandboxBusy(sandbox)}
            overlay={overlay}
            narrow={narrow}
          />
        )}
      </section>
    </PreviewProvider>
  );
}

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
// COMPACT: phones, where the diff panel toggle and Archive share one menu
// (shell.css hides the sandbox and repos chips at the same width).
const COMPACT = "(max-width: 420px)";

// useSessionDetail reads the session's worktrees (getSession), again when
// rev changes; a failure leaves the last ones (or none) and its code.
function useSessionDetail(
  sessionId: string,
  rev: number,
): { worktrees?: Worktree[]; error?: ErrorCode } {
  const [state, setState] = useState<{
    worktrees?: Worktree[];
    error?: ErrorCode;
  }>({});
  useEffect(() => {
    let live = true;
    getSession(sessionId).then(
      (s) => {
        if (live) setState({ worktrees: s.worktrees ?? [] });
      },
      (err: unknown) => {
        if (live) setState((p) => ({ ...p, error: errorCode(err) }));
      },
    );
    return () => {
      live = false;
    };
  }, [sessionId, rev]);
  return state;
}
