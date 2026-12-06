import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { errorCode, sendMessage, type EventSourceCtor } from "./api";
import type { Session, SessionStatus, SessionSummary } from "./api/types.gen";
import { NewSession, useKnownCatalog } from "./composer";
import {
  uploadAll,
  type Draft,
  type FailedDraft,
} from "./composer/attachments";
import { LogPage } from "./logs/LogPage";
import { useLogDot } from "./logs/useLogDot";
import {
  useAttentionBadge,
  useNavigateTarget,
  usePresence,
  usePushSync,
} from "./notifications";
import { Notifications, useSandboxNotice } from "./notify";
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
import { pathForRoute, routeFromLocation, routeFromPath } from "./shell/route";
import { ErrorBoundary, Fallback, ViewBoundary } from "./shell/ErrorBoundary";
import {
  ArchiveConfirm,
  forgetSends,
  type ArchiveFailure,
  type Echo,
} from "./shell/SessionView";
import {
  orderSessions,
  Sidebar,
  useGrouping,
  useSessionActions,
  useSessions,
  type SessionPatch,
} from "./sidebar";
import { byActivity, isSettled } from "./sidebar/group";
import { OpenSession } from "./timeline/SessionLink";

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
    removed,
    logRev,
    logAlertId,
    reload,
    reads,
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
  // A row's pin, mark done and archive, each undoable from the toast.
  const actions = useSessionActions({ sessions, patch, apply, hide, unhide });
  // The address the page opened with is where it starts: no first frame on
  // another session. An id the lists do not hold falls to the automatic
  // choice below, and the address is replaced.
  const [initialRoute] = useState(() =>
    routeFromLocation(location.pathname, location.search),
  );
  const [picked, setPicked] = useState<string | null>(
    initialRoute?.view === "session" ? initialRoute.id : null,
  );
  // Counts archives flushed on the way to the archived page: it reads its
  // list again when one has been sent.
  const [flushedRev, setFlushedRev] = useState(0);
  const [view, setView] = useState<View>(initialRoute?.view ?? "session");
  // How the archived page opens: from the search with its query and the
  // chosen session. n counts the searches' openings: each starts the page
  // anew; a plain one keeps a page already open as it is.
  const [archivedOpen, setArchivedOpen] = useState<{
    n: number;
    query?: string;
    id?: string;
  }>({ n: 0 });
  // New session mounts on first open and then stays mounted, hidden under
  // the other views: its draft and a start under way survive a look
  // elsewhere. A new key after a start begins the next one empty.
  const [newOpened, setNewOpened] = useState(initialRoute?.view === "new");
  const [newKey, setNewKey] = useState(0);
  // newFor: the project a project's "+" asked New session to switch to; seq
  // tells a second ask for the same project from the one already applied.
  const [newFor, setNewFor] = useState<{ projectId: string; seq: number }>();
  // The first message of the session started last, as sent.
  const [echoFor, setEchoFor] = useState<{ sessionId: string; echo: Echo }>();
  // First messages with images whose upload or send failed, by session:
  // the session's composer loads each into its box, whenever it shows.
  const [drafts, setDrafts] = useState<Readonly<Record<string, FailedDraft>>>(
    {},
  );
  const dropDraft = useCallback((id: string) => {
    setDrafts((d) => {
      if (!(id in d)) return d;
      const next = { ...d };
      delete next[id];
      return next;
    });
  }, []);
  // The client ids of first messages being sent or sent: a start retried
  // under the same client id (its answer lost) never sends twice.
  const firstSends = useRef(new Set<string>());
  // sendFirst sends a session's first message with images, whatever shows
  // meanwhile: the server made the session without it. The images first,
  // in order, then the message. A failure drops the echo (nothing was sent)
  // and hands the draft to the session's composer with the error.
  // The sessions whose first message is being sent: their composer takes
  // nothing meanwhile (a follow-up would start the first turn; a failed
  // draft loads into an empty box), and leaving the page asks first.
  const [firstPending, setFirstPending] = useState<ReadonlySet<string>>(
    () => new Set(),
  );
  const sendFirst = useCallback((sessionId: string, draft: Draft) => {
    const { clientId, text, items } = draft;
    if (firstSends.current.has(clientId)) return;
    firstSends.current.add(clientId);
    setFirstPending((s) => new Set(s).add(sessionId));
    uploadAll(sessionId, items)
      .then((attachments) =>
        sendMessage(sessionId, { clientId, text, attachments }),
      )
      .catch((err: unknown) => {
        firstSends.current.delete(clientId);
        setEchoFor((e) =>
          e?.sessionId === sessionId && e.echo.messageId === clientId
            ? undefined
            : e,
        );
        setDrafts((d) => ({
          ...d,
          [sessionId]: { ...draft, error: errorCode(err) },
        }));
      })
      .finally(() =>
        setFirstPending((s) => {
          const next = new Set(s);
          next.delete(sessionId);
          return next;
        }),
      );
  }, []);
  // A reload or close while a first message is sent loses its text and
  // images, and the session stays without it: the browser asks first.
  const anyFirstPending = firstPending.size > 0;
  useEffect(() => {
    if (!anyFirstPending) return;
    const ask = (e: BeforeUnloadEvent) => {
      e.preventDefault();
      // Older browsers (Chrome before 119) ask only with returnValue set.
      e.returnValue = true;
    };
    window.addEventListener("beforeunload", ask);
    return () => window.removeEventListener("beforeunload", ask);
  }, [anyFirstPending]);
  const viewRef = useRef(view);
  useEffect(() => {
    viewRef.current = view;
  });
  // Files dropped beside the composer: the browser would open them in place
  // of the app. A drop target that takes them handles the event first.
  useEffect(() => {
    const guard = (e: DragEvent) => {
      const dt = e.dataTransfer;
      if (!dt || !Array.from(dt.types).includes("Files")) return;
      if (e.defaultPrevented) return;
      e.preventDefault();
      if (e.type === "dragover") dt.dropEffect = "none";
    };
    window.addEventListener("dragover", guard);
    window.addEventListener("drop", guard);
    return () => {
      window.removeEventListener("dragover", guard);
      window.removeEventListener("drop", guard);
    };
  }, []);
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
  const current =
    sessions.find((s) => s.id === picked) ??
    hidden.find((s) => s.id === picked);
  // The open session's project, kept for when it is removed: an archive of
  // the session on screen (its header's, its row's, another tab's) opens New
  // session on its project, not another session the owner did not pick
  // (opening one would also mark it seen). Only a removal counts: a load
  // that misses the session for a moment moves nobody.
  const [shown, setShown] = useState<{ id: string; projectId: string }>();
  if (
    current &&
    (shown?.id !== current.id || shown.projectId !== current.projectId)
  ) {
    setShown({ id: current.id, projectId: current.projectId });
  }
  if (!current && shown && shown.id === picked && removed.has(picked)) {
    setShown(undefined);
    if (view === "session") {
      setNewFor((f) => ({
        projectId: shown.projectId,
        seq: (f?.seq ?? 0) + 1,
      }));
      setNewOpened(true);
      setView("new");
    }
  }
  const selected = current ?? (ordered.length > 0 ? ordered[0] : firstAside);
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

  // The address's or a notification's target still waiting: the owner's own
  // navigation drops it, or it would pull the view away later. Filled once
  // useNavigateTarget below has run.
  const cancelTarget = useRef<() => void>(() => {});
  // Picking a session in the sidebar shows it, from any page.
  const onSelect = useCallback((id: string) => {
    cancelTarget.current();
    // The first message's echo is for the handover right after creating:
    // a later visit mounts the session from its stream like any other.
    setEchoFor((e) => (e === undefined || e.sessionId === id ? e : undefined));
    setPicked(id);
    setView("session");
  }, []);
  // The header's and the sidebar's own page buttons.
  const navigate = useCallback((v: View) => {
    cancelTarget.current();
    setView(v);
  }, []);
  // The one sandbox's state: a notice in the stack.
  useSandboxNotice(sandbox, () => navigate("settings"));
  // A launcher pick or a project's "+" (projectId) switches New session to
  // that project; plain New session keeps what it shows.
  const startNew = useCallback((projectId?: string) => {
    cancelTarget.current();
    if (projectId) setNewFor((f) => ({ projectId, seq: (f?.seq ?? 0) + 1 }));
    setNewOpened(true);
    setView("new");
  }, []);
  // The archived page shows at once; an archive still waiting for its undo
  // is sent now, and the page reads its list again once it is.
  const flush = actions.flush;
  const openArchived = useCallback(
    (target?: { query?: string; id?: string }) => {
      cancelTarget.current();
      setArchivedOpen((cur) =>
        target ? { n: cur.n + 1, ...target } : { n: cur.n },
      );
      setView("archived");
      void flush().then((sent) => {
        if (sent) setFlushedRev((r) => r + 1);
      });
    },
    [flush],
  );
  // The tab says when it is in front (no push then), shows how many sessions
  // want attention, and keeps this browser's push subscription fresh.
  usePresence();
  useAttentionBadge(sessions);
  usePushSync();
  // A target from Back and Forward, or a message from the service worker
  // when a notification is clicked; it opens as a click in the sidebar or
  // on a header button would. A session
  // the list does not hold yet reads the lists again and is waited for.
  // Every session picked can resolve to (see selected): the listed ones and
  // those archived from their row whose undo still runs.
  const sessionIds = useMemo(
    () => [...sessions, ...hidden].map((s) => s.id),
    [sessions, hidden],
  );
  // The session whose header archive is on its way: no way back to it, Back
  // onto its address included.
  const [archiving, setArchiving] = useState<string>();
  const targetIds = useMemo(
    () =>
      archiving === undefined
        ? sessionIds
        : sessionIds.filter((id) => id !== archiving),
    [sessionIds, archiving],
  );
  const onTargetSession = useCallback(
    (id: string) => {
      onSelect(id);
      setDrawerOpen(false);
    },
    [onSelect],
  );
  const onTargetView = useCallback(
    (v: Exclude<View, "session">) => {
      if (v === "new") startNew();
      else if (v === "archived") openArchived();
      else setView(v);
      setDrawerOpen(false);
    },
    [startNew, openArchived],
  );
  // Back onto an address that names nothing shows what a reload of it
  // shows: the session view.
  const onTargetNone = useCallback(() => {
    setView("session");
    setDrawerOpen(false);
  }, []);
  const { pending, cancel } = useNavigateTarget({
    loaded,
    sessionIds: targetIds,
    reads,
    onSession: onTargetSession,
    onView: onTargetView,
    onNone: onTargetNone,
    reload,
  });
  useEffect(() => {
    cancelTarget.current = cancel;
  }, [cancel]);
  // ?preview=<host label>&to=<path>: a signed-out preview page sent the
  // owner here. Its session opens with the header's preview list open, to
  // open the asked target again signed in. Read once, at mount; the address
  // keeps it until the view is written there. An unknown label is ignored.
  // The ask is shown once: the list closing or a switch to another session
  // ends it.
  // previewWait: the query, until the list is loaded. Resolved during
  // render, not in an effect: the session opens in this very frame.
  const [previewWait, setPreviewWait] = useState(() =>
    readPreviewQuery(location.search),
  );
  const previewPending = previewWait !== undefined;
  const [previewAsk, setPreviewAsk] = useState<{
    sessionId: string;
    ask: PreviewAsk;
  }>();
  if (previewWait !== undefined && loaded) {
    setPreviewWait(undefined);
    const id = previewWait
      ? sessionIds.find((s) => shortId(s) === previewWait.short)
      : undefined;
    if (previewWait && id !== undefined) {
      setEchoFor((e) => (e?.sessionId === id ? e : undefined));
      setPicked(id);
      setView("session");
      setPreviewAsk({
        sessionId: id,
        ask: { port: previewWait.port, to: previewWait.to },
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
    (s: Session, echo?: Echo, draft?: Draft) => {
      apply({
        kind: "session.updated",
        session: s.summary,
        sessionId: s.summary.id,
      });
      // Its first message shows in the session at once, before the stream
      // brings it.
      if (echo) setEchoFor({ sessionId: s.summary.id, echo });
      if (draft) sendFirst(s.summary.id, draft);
      if (viewRef.current === "new") onSelect(s.summary.id);
      // The next one begins empty, on its own default project.
      setNewFor(undefined);
      setNewKey((k) => k + 1);
    },
    [apply, onSelect, sendFirst],
  );

  // The header's archive opens New session on the session's project at
  // once, its row gone, while the server stops and removes it. A refusal
  // brings it back with what the server said, wherever the owner went.
  // Every session that can still be brought back, for a refusal that
  // answers late (its callback is the one from when it was sent).
  const known = useRef(sessionIds);
  useEffect(() => {
    known.current = sessionIds;
  });
  // Set by a header archive: its session's address is no way back either,
  // the move to New session replaces it.
  const archivedAway = useRef(false);
  const onArchiving = useCallback(
    (s: SessionSummary) => {
      archivedAway.current = true;
      hide(s.id);
      setArchiving(s.id);
      setNewFor((f) => ({ projectId: s.projectId, seq: (f?.seq ?? 0) + 1 }));
      setNewOpened(true);
      setView("new");
    },
    [hide],
  );
  const [archiveFailure, setArchiveFailure] = useState<{
    sessionId: string;
    failure: ArchiveFailure;
  }>();
  const onArchiveFailed = useCallback(
    (id: string, failure: ArchiveFailure) => {
      setArchiving((a) => (a === id ? undefined : a));
      unhide(id);
      // Gone meanwhile (archived after all, or removed elsewhere): nothing
      // to bring back.
      if (!known.current.includes(id)) return;
      setArchiveFailure({ sessionId: id, failure });
      setEchoFor((e) =>
        e === undefined || e.sessionId === id ? e : undefined,
      );
      setPicked(id);
      setView("session");
      setDrawerOpen(false);
    },
    [unhide],
  );
  // Not taken by a view (none rendered) and the owner moved on: it must
  // not ask unasked when the session opens again later.
  if (archiveFailure && archiveFailure.sessionId !== picked) {
    setArchiveFailure(undefined);
  }
  const onArchiveFailureTaken = useCallback(
    () => setArchiveFailure(undefined),
    [],
  );
  const onArchived = useCallback(
    (id: string) => {
      setArchiving((a) => (a === id ? undefined : a));
      apply({ kind: "session.removed", sessionId: id });
      dropDraft(id);
    },
    [apply, dropDraft],
  );

  // The address names what shows, so a reload, Back and a copied link lead
  // back to it. Not while a target from the address waits: it is what the
  // address asks for. An address that names nothing live (no route, a
  // query, a session gone) is replaced, not stacked: Back must not lead
  // onto it again, nor is another spelling of the same route.
  // The address the last write (or check) found canonical.
  const lastWant = useRef<string | null>(null);
  useEffect(() => {
    if (!loaded || pending || previewPending) return;
    // No lists applied yet (a failed first load reports loaded, with none):
    // the address's session may still come, "/" must not overwrite it.
    if (view === "session" && !selectedId && reads === 0) return;
    const replace = archivedAway.current;
    archivedAway.current = false;
    const want =
      view === "session"
        ? selectedId
          ? pathForRoute({ view: "session", id: selectedId })
          : "/"
        : pathForRoute({ view });
    const here = location.pathname + location.search;
    const shownBefore = lastWant.current;
    lastWant.current = want;
    if (want === here) return;
    const route = routeFromPath(location.pathname);
    // "/" is the address of the empty session view; only when that was
    // shown is it an entry worth keeping.
    const dead =
      route === null
        ? here !== "/" || shownBefore !== "/"
        : location.search !== "" ||
          pathForRoute(route) !== location.pathname ||
          (route.view === "session" && !targetIds.includes(route.id));
    if (dead || replace) history.replaceState(history.state, "", want);
    else history.pushState(null, "", want);
  }, [view, selectedId, loaded, pending, previewPending, targetIds, reads]);

  const nav = <Nav view={view} onNavigate={navigate} />;
  const back =
    selected && selected.id !== archiving
      ? () => navigate("session")
      : undefined;
  const project = projects.find((p) => p.id === selected?.projectId);
  // Open sessions per project, for the Projects page's refusal of a delete.
  const openSessions = useMemo(() => {
    // Hidden ones count until removed: an archive under way may still fail.
    const n: Record<string, number> = {};
    for (const s of [...sessions, ...hidden]) {
      n[s.projectId] = (n[s.projectId] ?? 0) + 1;
    }
    return n;
  }, [sessions, hidden]);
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
            onOpenSettings={() => navigate("settings")}
            onOpenProjects={() => navigate("projects")}
            onOpenArchived={openArchived}
            onOpenLogs={() => navigate("logs")}
            logsOpen={view === "logs"}
            logUnseen={logDot.unseen}
            projectsError={projectsError ?? error}
            onPin={actions.pin}
            onSettle={actions.settle}
            onArchive={actions.archive}
          />
        </ErrorBoundary>
        {/* The row actions' notice is one slot of the app's stack; the
          hook keeps its own timer, queue and undo. */}
        <Notifications
          channel={{
            id: "session-actions",
            notice: actions.notice,
            onDismiss: actions.dismiss,
          }}
        />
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
                nav={nav}
                onCreated={onCreated}
                onAnswerLost={reload}
                onOpenSettings={() => navigate("settings")}
                onOpenProjects={() => navigate("projects")}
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
                key={archivedOpen.n}
                initialQuery={archivedOpen.query}
                focusId={archivedOpen.id}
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
              <OpenSession.Provider value={onSelect}>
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
                  onArchiving={onArchiving}
                  onArchiveFailed={onArchiveFailed}
                  archiveFailure={
                    archiveFailure?.sessionId === selected.id
                      ? archiveFailure.failure
                      : undefined
                  }
                  onArchiveFailureTaken={onArchiveFailureTaken}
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
                    echoFor?.sessionId === selected.id
                      ? echoFor.echo
                      : undefined
                  }
                  draft={drafts[selected.id]}
                  onDraftTaken={() => dropDraft(selected.id)}
                  firstPending={firstPending.has(selected.id)}
                  previewAsk={
                    previewAsk?.sessionId === selected.id
                      ? previewAsk.ask
                      : undefined
                  }
                  onPreviewAskDone={onPreviewAskDone}
                />
              </OpenSession.Provider>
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
