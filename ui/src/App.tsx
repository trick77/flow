import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import type { EventSourceCtor } from "./api";
import type { Session, SessionStatus } from "./api/types.gen";
import { NewSession, useKnownCatalog } from "./composer";
import { LogPage } from "./logs/LogPage";
import { useLogDot } from "./logs/useLogDot";
import {
  useAttentionBadge,
  useNavigateTarget,
  usePresence,
  usePushSync,
} from "./notifications";
import { ArchivedPage, ProjectsPage, SettingsPage } from "./pages";
import { parseLabel, shortId, type PreviewAsk } from "./preview";
import {
  DrawerContext,
  MenuButton,
  NARROW,
  Nav,
  readStored,
  SessionView,
  STORAGE_KEYS,
  useMediaQuery,
  writeStored,
  type View,
} from "./shell";
import { SIDEBAR_ID } from "./shell/drawer";
import { ErrorBoundary, Fallback, ViewBoundary } from "./shell/ErrorBoundary";
import { ArchiveConfirm, forgetSends, type Echo } from "./shell/SessionView";
import {
  lastUse,
  orderSessions,
  Sidebar,
  useGrouping,
  useSessionActions,
  useSessions,
  type SessionPatch,
} from "./sidebar";
import { byActivity, isSettled } from "./sidebar/group";

// The app: the session sidebar and, in the centre, the selected session, the
// start of a new one, or one of the pages the header's Projects and Settings
// buttons open. EventSource is injectable for tests (jsdom has none).
export function App({ EventSource }: { EventSource?: EventSourceCtor } = {}) {
  const { t } = useTranslation("shell");
  const {
    sessions,
    projects,
    sandbox,
    loaded,
    error,
    projectsError,
    profileRev,
    connectionsRev,
    setStatus,
    setSeen,
    patch,
    apply: applyList,
    hide,
    unhide,
    hidden,
    removedRev,
    logRev,
    logAlertId,
    reload,
  } = useSessions(EventSource);
  // Every answer the lists take: an archived session's sends go with it,
  // whether its own view or a row archived it.
  const apply = useCallback(
    (e: Parameters<typeof applyList>[0]) => {
      if (e.kind === "session.removed" && e.sessionId) forgetSends(e.sessionId);
      applyList(e);
    },
    [applyList],
  );
  // The Log row's dot: a warning or error the owner has not seen.
  const logDot = useLogDot(logAlertId);
  // A row's pin, mark done and archive, each undoable from the notice.
  const actions = useSessionActions({ sessions, patch, apply, hide, unhide });
  const [picked, setPicked] = useState<string | null>(null);
  // Counts archives flushed on the way to the archived page: it reads its
  // list again when one has been sent.
  const [flushedRev, setFlushedRev] = useState(0);
  const [view, setView] = useState<View>("session");
  // New session mounts on first open and then stays mounted, hidden under
  // the other views: its draft and a start under way survive a look
  // elsewhere. A new key after a start begins the next one empty.
  const [newOpened, setNewOpened] = useState(false);
  const [newKey, setNewKey] = useState(0);
  // newFor: the project a project's "+" asked New session to switch to; seq
  // tells a second ask for the same project from the one already applied.
  const [newFor, setNewFor] = useState<{ projectId: string; seq: number }>();
  // The first message of the session started last, as sent.
  const [echoFor, setEchoFor] = useState<{ sessionId: string; echo: Echo }>();
  const viewRef = useRef(view);
  useEffect(() => {
    viewRef.current = view;
  });
  // The catalog names the models in the composers; one shared state, so a
  // load that succeeds anywhere (New session) names them here too.
  const catalog = useKnownCatalog();

  // The picked session while it exists, else the first row in the sidebar.
  // A picked session archived from its row stays open until the archive is
  // sent (hidden): an undo finds its view, draft and terminal as they were.
  // With only set-aside sessions left, the most recent of them: the centre
  // must not say there are none while the Done shelf holds some.
  const ordered = useMemo(() => orderSessions(sessions), [sessions]);
  const firstAside = useMemo(
    () => sessions.filter(isSettled).sort(byActivity)[0],
    [sessions],
  );
  const selected =
    sessions.find((s) => s.id === picked) ??
    hidden.find((s) => s.id === picked) ??
    (ordered.length > 0 ? ordered[0] : firstAside);
  // Pin the automatic choice so a status change does not switch the view.
  if (selected && picked !== selected.id) setPicked(selected.id);

  const selectedId = selected?.id;
  const onStatus = useCallback(
    (status: SessionStatus) => {
      if (selectedId) setStatus(selectedId, status);
    },
    [selectedId, setStatus],
  );
  const onSeen = useCallback(() => {
    if (selectedId) setSeen(selectedId);
  }, [selectedId, setSeen]);
  const onUpdated = useCallback(
    (fields: SessionPatch) => {
      if (selectedId) patch(selectedId, fields);
    },
    [selectedId, patch],
  );
  const [grouping, setGrouping] = useGrouping(profileRev);
  // The rail (collapsed sidebar) is this browser's choice, wide screens only.
  const [rail, setRailState] = useState(
    () => readStored(STORAGE_KEYS.rail) === "1",
  );
  const setRail = useCallback((on: boolean) => {
    setRailState(on);
    writeStored(STORAGE_KEYS.rail, on ? "1" : "0");
  }, []);
  // Narrow: the sidebar is a drawer, opened by a header's menu button.
  const narrow = useMediaQuery(NARROW);
  const [drawerOpen, setDrawerOpen] = useState(false);
  const opener = useRef<HTMLElement | null>(null);
  if (!narrow && drawerOpen) setDrawerOpen(false);
  // An archive from a row that would lose work asks in that session's view:
  // it opens, from any page (on phones the drawer gives way to it).
  const [askSeen, setAskSeen] = useState(actions.asking);
  if (actions.asking !== askSeen) {
    setAskSeen(actions.asking);
    if (actions.asking) {
      setPicked(actions.asking.sessionId);
      setView("session");
      setDrawerOpen(false);
    }
  }
  const drawer = useMemo(
    () => ({
      narrow,
      open: drawerOpen,
      openDrawer: (el?: HTMLElement) => {
        opener.current = el ?? null;
        setDrawerOpen(true);
      },
    }),
    [narrow, drawerOpen],
  );
  // Closing gives focus back to the button that opened it; when that one is
  // gone (a new session or page shows) to the menu button of the view shown.
  const closeDrawer = useCallback(() => {
    setDrawerOpen(false);
    requestAnimationFrame(() => {
      const el = opener.current;
      if (el?.isConnected && el.offsetParent !== null) {
        el.focus();
        return;
      }
      document
        .querySelector<HTMLElement>(".view:not([hidden]) .menu-btn")
        ?.focus();
    });
  }, []);

  // Picking a session in the sidebar shows it, from any page.
  const onSelect = useCallback((id: string) => {
    // The first message's echo is for the handover right after creating:
    // a later visit mounts the session from its stream like any other.
    setEchoFor((e) => (e === undefined || e.sessionId === id ? e : undefined));
    setPicked(id);
    setView("session");
  }, []);
  // The tab says when it is in front (no push then), shows how many sessions
  // want attention, and keeps this browser's push subscription fresh.
  usePresence();
  useAttentionBadge(sessions);
  usePushSync();
  // A notification's target: the address the page opened with, or a
  // message from the service worker when a notification is clicked; it
  // opens as a click in the sidebar or on a header button would. A session
  // the list does not hold yet reads the lists again and is waited for.
  // Every session picked can resolve to (see selected): the listed ones and
  // those archived from their row whose undo still runs.
  const sessionIds = useMemo(
    () => [...sessions, ...hidden].map((s) => s.id),
    [sessions, hidden],
  );
  const onTargetSession = useCallback(
    (id: string) => {
      onSelect(id);
      setDrawerOpen(false);
    },
    [onSelect],
  );
  const onTargetView = useCallback((v: "settings" | "projects") => {
    setView(v);
    setDrawerOpen(false);
  }, []);
  useNavigateTarget({
    loaded,
    sessionIds,
    onSession: onTargetSession,
    onView: onTargetView,
    reload,
  });
  // ?preview=<host label>&to=<path>: a signed-out preview page sent the
  // owner here. Its session opens with the header's preview list open, to
  // open the asked target again signed in. Read once, at mount; the address
  // loses it right away. An unknown label is ignored. The ask is shown once:
  // the list closing or a switch to another session ends it.
  const [previewQuery] = useState(() => readPreviewQuery(location.search));
  useEffect(() => {
    if (previewQuery !== undefined) stripPreviewQuery();
  }, [previewQuery]);
  // pending: the query, until the list is loaded. Resolved during render,
  // not in an effect: the session opens in this very frame.
  const [pending, setPending] = useState(previewQuery);
  const [previewAsk, setPreviewAsk] = useState<{
    sessionId: string;
    ask: PreviewAsk;
  }>();
  if (pending !== undefined && loaded) {
    setPending(undefined);
    const id = pending
      ? sessionIds.find((s) => shortId(s) === pending.short)
      : undefined;
    if (pending && id !== undefined) {
      setEchoFor((e) => (e?.sessionId === id ? e : undefined));
      setPicked(id);
      setView("session");
      setPreviewAsk({
        sessionId: id,
        ask: { port: pending.port, to: pending.to },
      });
    }
  }
  const [askSeenAt, setAskSeenAt] = useState(selectedId);
  if (askSeenAt !== selectedId) {
    setAskSeenAt(selectedId);
    if (previewAsk && previewAsk.sessionId !== selectedId) {
      setPreviewAsk(undefined);
    }
  }
  const onPreviewAskDone = useCallback(() => setPreviewAsk(undefined), []);
  // A session just started is listed at once, before the stream announces
  // it, and opens if New session is still on screen; started from a hidden
  // New session it stays in the list and the view stays as it is.
  const onCreated = useCallback(
    (s: Session, echo?: Echo) => {
      apply({
        kind: "session.updated",
        session: s.summary,
        sessionId: s.summary.id,
      });
      // Its first message shows in the session at once, before the stream
      // brings it.
      if (echo) setEchoFor({ sessionId: s.summary.id, echo });
      if (viewRef.current === "new") onSelect(s.summary.id);
      // The next one begins empty, on its own default project.
      setNewFor(undefined);
      setNewKey((k) => k + 1);
    },
    [apply, onSelect],
  );

  const onArchived = useCallback(() => {
    if (selectedId) apply({ kind: "session.removed", sessionId: selectedId });
  }, [selectedId, apply]);

  const nav = <Nav view={view} onNavigate={setView} />;
  const back = selected ? () => setView("session") : undefined;
  const project = projects.find((p) => p.id === selected?.projectId);
  // Open sessions per project, for the Projects page's refusal of a delete.
  const openSessions = useMemo(() => {
    const n: Record<string, number> = {};
    for (const s of sessions) n[s.projectId] = (n[s.projectId] ?? 0) + 1;
    return n;
  }, [sessions]);
  // A project's "+" (projectId) switches New session to that project, as a
  // pick in its project menu does; plain New session keeps what it shows.
  // When each project was last worked in: the new session's project menu
  // lists by it once it is long.
  const lastUsed = useMemo(() => lastUse(sessions), [sessions]);
  const startNew = (projectId?: string) => {
    if (projectId) setNewFor((f) => ({ projectId, seq: (f?.seq ?? 0) + 1 }));
    setNewOpened(true);
    setView("new");
  };
  const appClass = [
    "app",
    rail && !narrow ? "rail" : "",
    narrow && drawerOpen ? "nav-open" : "",
  ]
    .filter(Boolean)
    .join(" ");
  return (
    <DrawerContext.Provider value={drawer}>
      <div className={appClass}>
        <ErrorBoundary
          label={t("sidebarBroken")}
          fallback={(retry) => (
            <aside className="sidebar" id={SIDEBAR_ID}>
              <Fallback label={t("sidebarBroken")} onRetry={retry} />
            </aside>
          )}
        >
          <Sidebar
            sessions={sessions}
            projects={projects}
            selectedId={view === "session" ? selectedId : undefined}
            onSelect={onSelect}
            onNewSession={startNew}
            newSessionOpen={view === "new"}
            loaded={loaded}
            error={error}
            grouping={grouping}
            onGrouping={setGrouping}
            rail={rail}
            onRail={setRail}
            narrow={narrow}
            drawerOpen={drawerOpen}
            onCloseDrawer={closeDrawer}
            onOpenSettings={() => setView("settings")}
            onOpenProjects={() => setView("projects")}
            onOpenArchived={() => {
              // The page shows at once; an archive still waiting for its undo
              // is sent now, and the page reads its list again once it is.
              setView("archived");
              void actions.flush().then((sent) => {
                if (sent) setFlushedRev((r) => r + 1);
              });
            }}
            onOpenLogs={() => setView("logs")}
            logsOpen={view === "logs"}
            logUnseen={logDot.unseen}
            projectsError={projectsError ?? error}
            onPin={actions.pin}
            onSettle={actions.settle}
            onArchive={actions.archive}
            notice={actions.notice}
            onDismissNotice={actions.dismiss}
          />
        </ErrorBoundary>
        {narrow && drawerOpen && (
          <div className="scrim" aria-hidden="true" onClick={closeDrawer} />
        )}
        <main className="main">
          {/* Each view has its own boundary: one that cannot render keeps
            its header (menu button, nav), the rest of the app stays. */}
          {newOpened && (
            <ViewBoundary nav={nav} resetKey={newKey} hidden={view !== "new"}>
              <NewSession
                key={newKey}
                hidden={view !== "new"}
                profileRev={profileRev}
                projects={projects}
                projectsLoaded={loaded}
                projectsError={projectsError ?? error}
                currentProjectId={selected?.projectId}
                pick={newFor}
                lastUse={lastUsed}
                nav={nav}
                onCreated={onCreated}
                onAnswerLost={reload}
                onOpenSettings={() => setView("settings")}
                onOpenProjects={() => setView("projects")}
              />
            </ViewBoundary>
          )}
          {view === "projects" && (
            <ViewBoundary nav={nav}>
              <ProjectsPage
                projects={projects}
                openSessions={openSessions}
                loaded={loaded}
                error={projectsError ?? error}
                onEvent={apply}
                sandbox={sandbox}
                nav={nav}
                onBack={back}
              />
            </ViewBoundary>
          )}
          {view === "settings" && (
            <ViewBoundary nav={nav}>
              <SettingsPage
                sandbox={sandbox}
                nav={nav}
                onBack={back}
                connectionsRev={connectionsRev}
                profileRev={profileRev}
              />
            </ViewBoundary>
          )}
          {view === "archived" && (
            <ViewBoundary nav={nav}>
              <ArchivedPage
                projects={projects}
                rev={removedRev + flushedRev}
                nav={nav}
                onBack={back}
              />
            </ViewBoundary>
          )}
          {view === "logs" && (
            <ViewBoundary nav={nav}>
              <LogPage
                projects={projects}
                logRev={logRev}
                logAlertId={logAlertId}
                markSeen={logDot.markSeen}
                nav={nav}
                onBack={back}
              />
            </ViewBoundary>
          )}
          {/* The session stays mounted under a page: its draft, terminal and
            stream survive a look at Projects or Settings. */}
          {selected ? (
            <ViewBoundary
              nav={nav}
              name={t("session")}
              resetKey={selected.id}
              hidden={view !== "session"}
              // An archive from the sidebar asks here: a view that cannot
              // render still asks, so its session can still be archived.
              extra={
                actions.asking?.sessionId === selected.id && (
                  <ArchiveConfirm
                    title={selected.title}
                    check={actions.asking.check}
                    onConfirm={actions.confirmArchive}
                    onCancel={actions.cancelArchive}
                  />
                )
              }
            >
              <SessionView
                key={selected.id}
                session={selected}
                sandbox={sandbox}
                projectName={project?.name}
                catalog={catalog}
                EventSource={EventSource}
                onStatus={onStatus}
                onSeen={onSeen}
                onUpdated={onUpdated}
                onArchived={onArchived}
                archiveAsk={
                  actions.asking?.sessionId === selected.id
                    ? actions.asking.check
                    : undefined
                }
                onConfirmArchive={actions.confirmArchive}
                onCancelArchive={actions.cancelArchive}
                nav={nav}
                hidden={view !== "session"}
                echo={
                  echoFor?.sessionId === selected.id ? echoFor.echo : undefined
                }
                previewAsk={
                  previewAsk?.sessionId === selected.id
                    ? previewAsk.ask
                    : undefined
                }
                onPreviewAskDone={onPreviewAskDone}
              />
            </ViewBoundary>
          ) : view !== "session" ? null : (
            <section className="view" aria-label={t("session")}>
              <header className="hdr">
                <MenuButton />
                <span className="hdr-spacer" />
                {nav}
              </header>
              {loaded && !error && (
                <div className="empty-start">
                  <p className="big">{t("empty")}</p>
                  <p>{t("emptyHint")}</p>
                  <button
                    type="button"
                    className="btn primary empty-new"
                    onClick={() => startNew()}
                  >
                    {t("newSession")}
                  </button>
                </div>
              )}
            </section>
          )}
        </main>
      </div>
    </DrawerContext.Provider>
  );
}

// readPreviewQuery reads ?preview=<host label>&to=<path>: the session's
// short id and the port of the label (flow-<short>-<port>), the path the
// page was on. undefined without the parameter; null for a label that is
// none.
function readPreviewQuery(
  search: string,
): { short: string; port: number; to?: string } | null | undefined {
  const q = new URLSearchParams(search);
  const label = q.get("preview");
  if (label === null) return undefined;
  const parsed = parseLabel(label);
  if (!parsed) return null;
  const to = q.get("to");
  return to?.startsWith("/") ? { ...parsed, to } : parsed;
}

// stripPreviewQuery drops ?preview and its to from the address.
function stripPreviewQuery() {
  const url = new URL(window.location.href);
  url.searchParams.delete("preview");
  url.searchParams.delete("to");
  window.history.replaceState(window.history.state, "", url.toString());
}
