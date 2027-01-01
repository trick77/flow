import {
  memo,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type ReactNode,
} from "react";
import { useTranslation } from "react-i18next";

import { errorCode, sendMessage, type EventSourceCtor } from "./api";
import type {
  AppEvent,
  Project,
  Session,
  SessionStatus,
  SessionSummary,
} from "./api/types.gen";
import { ChatButton, ChatProvider, useChats } from "./chat";
import { NewSession, useKnownCatalog } from "./composer";
import type { SpecPick } from "./composer/NewSession";
import type { BuildWay } from "./course/BuildChoice";
import { toldRepos } from "./shell/repos";
import { specLinks } from "./shell/specs";
import { AskBanner, focusAskBanner } from "./egress/AskBanner";
import { joinFollowers, useEgressAsks } from "./egress/useEgressAsks";
import { useEgressUnseen } from "./egress/useEgressUnseen";
// The lazy pages' styles keep their place in the cascade, before the sidebar's
// and index.css: left to the pages' chunks they would come last and win.
import "./pages/pages.css";
import "./usage/usage.css";
import "./system/system.css";
import "./schedules/schedules.css";
import {
  uploadAll,
  type Draft,
  type FailedDraft,
} from "./composer/attachments";
import { lazyPage, preloadChunks } from "./lazyPage";
import { useAttentionBadge } from "./notifications/useAttentionBadge";
import { useNavigateTarget } from "./notifications/useNavigateTarget";
import { usePresence } from "./notifications/usePresence";
import { usePushSync } from "./notifications/usePushSync";
import {
  clear,
  Notifications,
  show,
  showFailure,
  useSandboxNotice,
  useSandboxUpdateNotice,
  useStaleBuild,
} from "./notify";
import {
  parseLabel,
  SessionByShort,
  shortId,
  type PreviewAsk,
} from "./preview";
import {
  DrawerContext,
  MenuButton,
  NARROW,
  readStored,
  SessionView,
  STORAGE_KEYS,
  useMediaQuery,
  useSessionTitle,
  writeStored,
  type View,
} from "./shell";
import { SIDEBAR_ID } from "./shell/drawer";
import {
  PAGE_TITLES,
  pathForRoute,
  routeFromLocation,
  routeFromPath,
  specFromSearch,
  type SettingsTab,
} from "./shell/route";
import { useSchedules } from "./schedules/useSchedules";
import { useSignalNotice } from "./signals/useSignalNotice";
import { useSignals } from "./signals/useSignals";
import { ErrorBoundary, Fallback, ViewBoundary } from "./shell/ErrorBoundary";
import {
  ArchiveConfirm,
  forgetSends,
  holdsSends,
  type Echo,
} from "./shell/SessionView";
import {
  cancelWarmView,
  forgetView,
  useWarmWaiting,
  warmView,
} from "./shell/warm";
import {
  orderSessions,
  Sidebar,
  useGrouping,
  useSessionActions,
  useSessions,
  type SessionPatch,
} from "./sidebar";
import { byActivity, isChild, isSettled, shelved } from "./sidebar/group";
import { createScratch, isScratch, unusedScratch } from "./sidebar/scratch";
import { useAutoDone } from "./sidebar/useAutoDone";
import {
  ListedSession,
  MainSession,
  OpenSession,
} from "./timeline/SessionLink";
import { OpenUnit, RevealContext, type Reveal } from "./timeline/reveal";

// The pages, each a chunk of its own: the app starts without them. An area's
// index that exports its page must not be imported here, not even for a hook:
// it would pull the page back into the start.
const ProjectsPage = lazyPage(() =>
  import("./pages/ProjectsPage").then((m) => m.ProjectsPage),
);
const SettingsPage = lazyPage(() =>
  import("./pages/SettingsPage").then((m) => m.SettingsPage),
);
const ArchivedPage = lazyPage(() =>
  import("./pages/ArchivedPage").then((m) => m.ArchivedPage),
);
const NetworkPage = lazyPage(() =>
  import("./egress/NetworkPage").then((m) => m.NetworkPage),
);
const SchedulesPage = lazyPage(() =>
  import("./schedules/SchedulesPage").then((m) => m.SchedulesPage),
);
const ScheduleDetailPage = lazyPage(() =>
  import("./schedules/ScheduleDetailPage").then((m) => m.ScheduleDetailPage),
);
const SignalsPage = lazyPage(() =>
  import("./signals/SignalsPage").then((m) => m.SignalsPage),
);
const SignalDetailPage = lazyPage(() =>
  import("./signals/SignalDetailPage").then((m) => m.SignalDetailPage),
);
const LogPage = lazyPage(() => import("./logs/LogPage").then((m) => m.LogPage));
const UsagePage = lazyPage(() =>
  import("./usage/UsagePage").then((m) => m.UsagePage),
);
const SystemPage = lazyPage(() =>
  import("./system/SystemPage").then((m) => m.SystemPage),
);

// whenIdle runs fn once the browser has nothing to do; the answer cancels it.
// Safari has no requestIdleCallback: there it waits out the start's work.
function whenIdle(fn: () => void): () => void {
  if (typeof window.requestIdleCallback !== "function") {
    const timer = setTimeout(fn, 3000);
    return () => clearTimeout(timer);
  }
  const id = window.requestIdleCallback(fn, { timeout: 10_000 });
  return () => window.cancelIdleCallback(id);
}

// The notice slot of a scratch project that could not be made.
const SCRATCH_SLOT = "scratch-create";

// The longest the page left stays after a click on a session: that one shows
// then, complete or not.
const STAGE_MS = 300;

// Center is what is on screen, which lags behind where the owner went (view,
// selected): the view and the session mounted for it or under it. staged: the
// session gone to, mounted invisibly until it is complete or STAGE_MS is over.
interface Center {
  view: View;
  sessionId?: string;
  staged?: string;
}

// The app: the session sidebar and, in the centre, the selected session, the
// start of a new one, or one of the pages the account menu opens.
// EventSource is injectable for tests (jsdom has none).
export function App({ EventSource }: { EventSource?: EventSourceCtor } = {}) {
  const { t } = useTranslation("shell");
  const titleOf = useSessionTitle();
  // The schedules follow the stream useSessions holds.
  const sched = useSchedules();
  // So do the signals an outside scanner pushed to Flow.
  const sig = useSignals();
  // The open network questions follow the same stream.
  const egressAsks = useEgressAsks();
  // So do the unapproved hosts not seen yet (the Settings dot).
  const egressUnseen = useEgressUnseen();
  // The Flow chats do too (their list; the panel's own stream is its own).
  const chats = useChats();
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
  // An archived session's sends, failed first message and all that was read
  // of it go with it, whichever tab archived it: from the stream and from our
  // own answers.
  const forgetRemoved = useCallback(
    (e: AppEvent) => {
      if (e.kind !== "session.removed" || !e.sessionId) return;
      forgetSends(e.sessionId);
      forgetView(e.sessionId);
      dropDraft(e.sessionId);
    },
    [dropDraft],
  );
  const follower = useMemo(
    () =>
      joinFollowers(
        sched.follower,
        sig.follower,
        egressAsks.follower,
        egressUnseen.follower,
        chats.follower,
        { onEvent: forgetRemoved, onOpen: () => {} },
      ),
    [
      sched.follower,
      sig.follower,
      egressAsks.follower,
      egressUnseen.follower,
      chats.follower,
      forgetRemoved,
    ],
  );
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
    reload,
    reads,
  } = useSessions(EventSource, follower);
  // The app is up: the pages and the terminal load in the background, so the
  // first look at one does not wait for its chunk.
  useEffect(() => {
    if (!loaded) return;
    return whenIdle(() => void preloadChunks());
  }, [loaded]);
  // Every answer the lists take.
  const apply = useCallback(
    (e: Parameters<typeof applyList>[0]) => {
      forgetRemoved(e);
      applyList(e);
    },
    [applyList, forgetRemoved],
  );
  // A row's pin, mark done and archive, each undoable from the toast.
  const actions = useSessionActions({ sessions, patch, apply, hide, unhide });
  // The same functions in every render: SessionSlot is memoised.
  const actionsNow = useRef(actions);
  useEffect(() => {
    actionsNow.current = actions;
  });
  const confirmArchive = useCallback(
    () => actionsNow.current.confirmArchive(),
    [],
  );
  const cancelArchive = useCallback(
    () => actionsNow.current.cancelArchive(),
    [],
  );
  // The address the page opened with is where it starts: no first frame on
  // another session. An id the lists do not hold falls to the automatic
  // choice below, and the address is replaced.
  const [initialRoute] = useState(() =>
    routeFromLocation(location.pathname, location.search),
  );
  const [picked, setPicked] = useState<string | null>(
    initialRoute?.view === "session" ? initialRoute.id : null,
  );
  // The unit of a build picked on its line in the sidebar: the build's
  // timeline shows its call (RevealContext) and the line is the current one,
  // until the owner picks a session.
  const [unitAsk, setUnitAsk] = useState<
    { sessionId: string; ask: Reveal } | undefined
  >(undefined);
  const askN = useRef(0);
  // Counts archives flushed on the way to the archived page: it reads its
  // list again when one has been sent.
  const [flushedRev, setFlushedRev] = useState(0);
  const [view, setView] = useState<View>(initialRoute?.view ?? "session");
  // The schedule whose own page the schedules view shows; null: the list.
  const [scheduleId, setScheduleId] = useState<string | null>(
    initialRoute?.view === "schedules" ? (initialRoute.id ?? null) : null,
  );
  // The signal whose own page the signals view shows; null: the list.
  const [signalId, setSignalId] = useState<string | null>(
    initialRoute?.view === "signals" ? (initialRoute.id ?? null) : null,
  );
  // The settings tab last shown in this page load.
  const [settingsTab, setSettingsTab] = useState<SettingsTab>(
    initialRoute?.view === "settings"
      ? (initialRoute.tab ?? "general")
      : "general",
  );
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
  // repoIds: the repositories the launcher's pick named.
  const [newFor, setNewFor] = useState<{
    projectId: string;
    repoIds?: string[];
    seq: number;
  }>();
  const newSeqRef = useRef(newFor?.seq);
  useEffect(() => {
    newSeqRef.current = newFor?.seq;
  });
  // newSpec: the spec session an address (/new?spec=<id>) or startNew asked
  // New session to build from (as: the way picked on its Build step) or
  // to revise; seq as newFor's.
  const [newSpec, setNewSpec] = useState<SpecPick | undefined>(() => {
    const id =
      initialRoute?.view === "new"
        ? specFromSearch(location.search)
        : undefined;
    return id === undefined ? undefined : { id, seq: 1 };
  });
  // The first message of the session started last, as sent.
  const [echoFor, setEchoFor] = useState<{ sessionId: string; echo: Echo }>();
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
  const removedRef = useRef(removed);
  useEffect(() => {
    removedRef.current = removed;
  });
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
        // Its session went meanwhile: no composer takes the draft any more.
        if (removedRef.current.has(sessionId)) return;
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
  // Refuses file drops no composer takes: the browser would open them in
  // place of the app. The composers listen on the window themselves.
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
    () =>
      sessions.filter((s) => isSettled(s) && !isChild(s)).sort(byActivity)[0],
    [sessions],
  );
  const find = (id: string | null | undefined) =>
    sessions.find((s) => s.id === id) ?? hidden.find((s) => s.id === id);
  const pickedSession = find(picked);
  // The address the page opened with names a child: its main session opens.
  const [openedWith, setOpenedWith] = useState(picked);
  if (openedWith !== null && (pickedSession || picked !== openedWith)) {
    setOpenedWith(null);
    if (pickedSession && picked === openedWith && isChild(pickedSession)) {
      setPicked(pickedSession.parentId ?? null);
    }
  }
  // The open session's project, kept for when it is removed: an archive of
  // the session on screen (its header's, its row's, another tab's) opens New
  // session on its project, not another session the owner did not pick
  // (opening one would also mark it seen). Only a removal counts: a load
  // that misses the session for a moment moves nobody. parentId: a child's
  // main session.
  const [shown, setShown] = useState<{
    id: string;
    projectId: string;
    parentId?: string;
  }>();
  // A child shows only while its main session is listed: gone itself, or its
  // main session being archived, the main session shows.
  const main =
    pickedSession && isChild(pickedSession)
      ? find(pickedSession.parentId)
      : !pickedSession && shown?.id === picked && shown?.parentId
        ? find(shown.parentId)
        : undefined;
  const current =
    pickedSession &&
    (!isChild(pickedSession) || (main && !hidden.includes(main)))
      ? pickedSession
      : main;
  if (
    current &&
    (shown?.id !== current.id || shown.projectId !== current.projectId)
  ) {
    setShown({
      id: current.id,
      projectId: current.projectId,
      parentId: current.parentId,
    });
  }
  if (
    !current &&
    shown &&
    shown.id === picked &&
    (removed.has(picked) || (shown.parentId && removed.has(shown.parentId)))
  ) {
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
  const [center, setCenter] = useState<Center>({ view });
  // The session just started: it shows at once, its first message in it.
  const [fresh, setFresh] = useState<string>();
  // mounted is a session as its view needs it: a child with its main session.
  const mounted = (id: string | undefined) => {
    const s = find(id);
    if (!s || !isChild(s)) return s && { session: s };
    const main = find(s.parentId);
    return main && { session: s, main };
  };
  const base = mounted(center.sessionId);
  const direct =
    view !== "session" ||
    selectedId === undefined ||
    selectedId === center.sessionId ||
    selectedId === fresh ||
    // Nothing on screen to keep.
    (center.view === "session" && base === undefined);
  // Set during render: the frame after the click has the stage already.
  if (direct) {
    if (
      center.view !== view ||
      center.sessionId !== selectedId ||
      center.staged !== undefined
    )
      setCenter({ view, sessionId: selectedId });
  } else if (center.staged !== selectedId) {
    setCenter({ ...center, staged: selectedId });
  }
  const { view: onPage, staged } = center;
  // When the owner last picked a session: STAGE_MS counts from there, not
  // from the end of the work the click started.
  const pickedAt = useRef(-Infinity);
  const unstage = useCallback((id: string) => {
    setCenter((c) =>
      c.staged === id ? { view: "session", sessionId: id } : c,
    );
  }, []);
  // The drawer closed while a session was on the stage: the focus goes to
  // that one's menu button once it shows.
  const menuFocus = useRef(false);
  useEffect(() => {
    if (staged === undefined) {
      // Unless that view put the focus in its composer.
      if (menuFocus.current && !inComposer()) focusMenu();
      menuFocus.current = false;
      return;
    }
    const since = performance.now() - pickedAt.current;
    const timer = setTimeout(
      () => unstage(staged),
      since < STAGE_MS ? STAGE_MS - since : STAGE_MS,
    );
    // Two composers listen on the window: neither view takes a file now.
    const refuse = (e: DragEvent) => {
      e.preventDefault();
      e.stopImmediatePropagation();
    };
    window.addEventListener("drop", refuse, true);
    return () => {
      clearTimeout(timer);
      window.removeEventListener("drop", refuse, true);
    };
  }, [staged, unstage]);
  // The session whose view was complete last.
  const [readyId, setReadyId] = useState<string>();
  const onReady = useCallback(
    (id: string) => {
      setReadyId(id);
      unstage(id);
    },
    [unstage],
  );
  // Reading ahead never starts the sandbox: the log lives in it.
  const warm = sandbox?.state === "warm";
  const onWarm = useCallback(
    (s: SessionSummary) => {
      if (s.id !== center.sessionId && s.id !== staged)
        warmView(s, { EventSource, hovered: true });
    },
    [center.sessionId, staged, EventSource],
  );
  useWarmWaiting(ordered, {
    enabled:
      warm &&
      staged === undefined &&
      (center.view !== "session" || readyId === center.sessionId),
    shownId: center.sessionId,
    EventSource,
  });
  // Only a session that shows: the automatic choice behind a page was not
  // read, nor one still on the stage.
  useAutoDone(
    sessions,
    center.view === "session" ? center.sessionId : undefined,
    actions.tidy,
  );
  // Another session is selected, however it came (the address, a
  // notification): the ask is over, coming back shows the build as it stands.
  if (unitAsk && selectedId !== undefined && unitAsk.sessionId !== selectedId) {
    setUnitAsk(undefined);
  }
  // The unit asked for, while its build is the session shown.
  const shownAsk =
    view === "session" && unitAsk?.sessionId === selectedId
      ? unitAsk?.ask
      : undefined;
  // Whose address shows: a child's is its main session's.
  const addressId = selected && (selected.parentId || selected.id);
  const selectedRef = useRef(selectedId);
  useEffect(() => {
    selectedRef.current = selectedId;
  });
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
      // The view the drawer led to put the focus in its composer: it stays.
      if (inComposer()) return;
      const el = opener.current;
      if (el?.isConnected && el.offsetParent !== null) {
        // The view still standing for the session picked takes none.
        if (el.closest("[inert]")) menuFocus.current = true;
        else el.focus();
        return;
      }
      focusMenu();
    });
  }, []);

  // The address's or a notification's target still waiting: the owner's own
  // navigation drops it, or it would pull the view away later. Filled once
  // useNavigateTarget below has run.
  const cancelTarget = useRef<() => void>(() => {});
  // Picking a session in the sidebar shows it, from any page.
  const onSelect = useCallback((id: string) => {
    cancelTarget.current();
    pickedAt.current = performance.now();
    setUnitAsk(undefined);
    setFresh(undefined);
    // The first message's echo is for the handover right after creating:
    // a later visit mounts the session from its stream like any other.
    setEchoFor((e) => (e === undefined || e.sessionId === id ? e : undefined));
    setPicked(id);
    setView("session");
  }, []);
  // A unit's line in the sidebar shows its build at the unit's call.
  const onUnit = useCallback(
    (sessionId: string, toolId: string) => {
      onSelect(sessionId);
      askN.current += 1;
      setUnitAsk({ sessionId, ask: { toolId, n: askN.current } });
    },
    [onSelect],
  );
  // The header's and the sidebar's own page buttons.
  const navigate = useCallback((v: View) => {
    cancelTarget.current();
    setView(v);
  }, []);
  // The schedules: their list, or one schedule's own page (id).
  const openSchedules = useCallback((id?: string) => {
    cancelTarget.current();
    setScheduleId(id ?? null);
    setView("schedules");
  }, []);
  // The signals: their list, or one signal's own page (id).
  const openSignals = useCallback((id?: string) => {
    cancelTarget.current();
    setSignalId(id ?? null);
    setView("signals");
  }, []);
  // The Settings page: the tab given, else the one shown last.
  const openSettings = useCallback((tab?: SettingsTab) => {
    cancelTarget.current();
    if (tab) setSettingsTab(tab);
    setView("settings");
  }, []);
  // The one sandbox's state: a notice in the stack. Its Settings action
  // opens the Sandbox tab, and the notice keeps it off while that tab shows.
  useSandboxNotice(
    sandbox,
    () => openSettings("sandbox"),
    view === "settings" && settingsTab === "sandbox",
  );
  // The sticky "Sandbox updated" while its rebuild by itself is unseen.
  useSandboxUpdateNotice(sandbox);
  // A deploy leaves an open tab on the old code: it reloads, but not over a
  // message of any session that is still being sent or failed.
  useStaleBuild(
    () => anyFirstPending || Object.keys(drafts).length > 0 || holdsSends(),
  );
  // The sticky "New signal" while signals the owner has not been told of
  // are in the list.
  useSignalNotice(
    sig.signals,
    sig.loaded,
    sig.error,
    openSignals,
    view === "signals",
  );
  // The reasons for the dot on Settings and the avatar.
  const outdated = sandbox?.outdated === true;
  const settingsAlerts = useMemo(
    () => (outdated ? [t("settingsAlert")] : []),
    [outdated, t],
  );
  // A launcher pick or a project's "+" (projectId) switches New session to
  // that project, a spec session to build from or revise (spec) to that
  // spec; plain New session keeps what it shows.
  const startNew = useCallback(
    (projectId?: string, spec?: Omit<SpecPick, "seq">, repoIds?: string[]) => {
      cancelTarget.current();
      if (projectId)
        setNewFor((f) => ({ projectId, repoIds, seq: (f?.seq ?? 0) + 1 }));
      if (spec) setNewSpec((f) => ({ ...spec, seq: (f?.seq ?? 0) + 1 }));
      setNewOpened(true);
      setView("new");
    },
    [],
  );
  const newIn = useCallback(
    (projectId?: string, repoIds?: string[]) =>
      startNew(projectId, undefined, repoIds),
    [startNew],
  );
  // A new empty project, with New session on it. The project is listed in
  // the same render as the pick: New session falls back to another project
  // for a pick it does not find. One at a time: a double click makes one.
  // The owner went elsewhere or picked another project meanwhile: the
  // project is listed, the view stays.
  const scratching = useRef(false);
  const starting = useRef(false);
  const onBusy = useCallback((busy: boolean) => {
    starting.current = busy;
  }, []);
  const newScratch = useCallback(async () => {
    // New session drops a pick during a start: made, it would never show.
    if (starting.current) {
      // Cleared first: a second ask shows for its full time.
      clear(SCRATCH_SLOT);
      show(SCRATCH_SLOT, {
        title: t("scratchWhileStarting", { ns: "sidebar" }),
        body: "",
        icon: "clock",
      });
      return;
    }
    if (scratching.current) return;
    // An idle scratch project (no session but shelved ones, so no head in
    // the sidebar) is reused: New session on it, nothing made. The shelf is
    // the sidebar's: a hidden parent takes no child there.
    const onShelf = shelved(sessions);
    const unused = unusedScratch(
      projects,
      [...sessions, ...hidden].filter((s) => !onShelf(s)),
    );
    if (unused) {
      clear(SCRATCH_SLOT);
      startNew(unused.id);
      return;
    }
    scratching.current = true;
    clear(SCRATCH_SLOT);
    const atView = viewRef.current;
    const atSession = selectedRef.current;
    const atPick = newSeqRef.current;
    try {
      const p = await createScratch(
        projects,
        t("scratchName", { ns: "sidebar" }),
      );
      apply({ kind: "project.updated", project: p, projectId: p.id });
      if (
        viewRef.current === atView &&
        selectedRef.current === atSession &&
        newSeqRef.current === atPick
      ) {
        startNew(p.id);
      }
    } catch (err) {
      showFailure(SCRATCH_SLOT, { code: errorCode(err) });
    } finally {
      scratching.current = false;
    }
  }, [projects, sessions, hidden, t, apply, startNew]);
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
  // The tab says when it is in front (no push then) and keeps this browser's
  // push subscription fresh.
  usePresence();
  usePushSync();
  // A target from Back and Forward, or a message from the service worker
  // when a notification is clicked; it opens as a click in the sidebar or
  // on a header button would. A session
  // the list does not hold yet reads the lists again and is waited for.
  // Every session picked can resolve to (see selected): the listed ones and
  // those archived from their row whose undo still runs; a child only with
  // its main session among them. Each with its main session, which is itself
  // for any but a child.
  const mains = useMemo(() => {
    const all = [...sessions, ...hidden];
    const ids = new Set(all.filter((s) => !isChild(s)).map((s) => s.id));
    const out = new Map<string, string>();
    for (const s of all) {
      const id = isChild(s) ? (s.parentId ?? "") : s.id;
      if (ids.has(id)) out.set(s.id, id);
    }
    return out;
  }, [sessions, hidden]);
  const sessionIds = useMemo(() => [...mains.keys()], [mains]);
  const byShort = useCallback(
    (short: string) => sessionIds.find((id) => shortId(id) === short),
    [sessionIds],
  );
  const mainOf = useCallback((id: string) => mains.get(id), [mains]);
  const listed = useMemo(
    () => new Map([...sessions, ...hidden].map((s) => [s.id, s])),
    [sessions, hidden],
  );
  const listedSession = useCallback(
    (id: string) => {
      const s = listed.get(id);
      return (
        s && {
          title: s.title,
          status: s.status,
          provider: s.provider,
          model: s.model,
        }
      );
    },
    [listed],
  );
  // redirected counts the targets that named a child: its main session opens,
  // and the address is corrected even when that showed already.
  const [redirected, setRedirected] = useState(0);
  const onTargetSession = useCallback(
    (id: string) => {
      const main = mainOf(id) ?? id;
      if (main !== id) setRedirected((n) => n + 1);
      onSelect(main);
      setDrawerOpen(false);
    },
    [onSelect, mainOf],
  );
  const onTargetView = useCallback(
    (
      v: Exclude<View, "session">,
      pageId?: string,
      settingsTabOf?: SettingsTab,
    ) => {
      if (v === "new") startNew();
      else if (v === "archived") openArchived();
      else if (v === "schedules") openSchedules(pageId);
      else if (v === "signals") openSignals(pageId);
      else if (v === "settings") {
        setSettingsTab(settingsTabOf ?? "general");
        setView(v);
      } else setView(v);
      setDrawerOpen(false);
    },
    [startNew, openArchived, openSchedules, openSignals],
  );
  // Back onto an address that names nothing shows what a reload of it
  // shows: the session view.
  const onTargetNone = useCallback(() => {
    setView("session");
    setDrawerOpen(false);
  }, []);
  const { pending, cancel } = useNavigateTarget({
    loaded,
    sessionIds,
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
    const id = previewWait ? byShort(previewWait.short) : undefined;
    if (previewWait && id !== undefined) {
      const main = mainOf(id) ?? id;
      setEchoFor((e) => (e?.sessionId === main ? e : undefined));
      setPicked(main);
      setView("session");
      // A child's preview is not its main session's: only the view opens.
      if (main === id) {
        setPreviewAsk({
          sessionId: id,
          ask: { port: previewWait.port, to: previewWait.to },
        });
      }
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
      if (viewRef.current === "new") {
        onSelect(s.summary.id);
        setFresh(s.summary.id);
      }
      // The next one begins empty, on its own default project.
      setNewFor(undefined);
      setNewSpec(undefined);
      setNewKey((k) => k + 1);
    },
    [apply, onSelect, sendFirst],
  );

  // The address names what shows, so a reload, Back and a copied link lead
  // back to it. Not while a target from the address waits: it is what the
  // address asks for. An address that names nothing live (no route, a
  // query, a session gone) is replaced, not stacked: Back must not lead
  // onto it again, nor is another spelling of the same route. A child shows
  // under its main session's address: its own is replaced too.
  // The address the last write (or check) found canonical.
  const lastWant = useRef<string | null>(null);
  useEffect(() => {
    if (!loaded || pending || previewPending) return;
    // No lists applied yet (a failed first load reports loaded, with none):
    // the address's session may still come, "/" must not overwrite it.
    if (view === "session" && !addressId && reads === 0) return;
    const want =
      view === "session"
        ? addressId
          ? pathForRoute({ view: "session", id: addressId })
          : "/"
        : view === "schedules"
          ? pathForRoute({ view, id: scheduleId ?? undefined })
          : view === "signals"
            ? pathForRoute({ view, id: signalId ?? undefined })
            : view === "settings"
              ? pathForRoute({ view, tab: settingsTab })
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
          (route.view === "session" && mainOf(route.id) !== route.id);
    // A settings address already shown, another tab of it: replaced, not
    // stacked (a click and the arrow keys alike), so one Back leaves
    // Settings. Entering Settings from elsewhere stays a push.
    const tabShift = view === "settings" && route?.view === "settings";
    if (dead || tabShift) history.replaceState(history.state, "", want);
    else history.pushState(null, "", want);
  }, [
    view,
    scheduleId,
    signalId,
    settingsTab,
    addressId,
    loaded,
    pending,
    previewPending,
    mainOf,
    reads,
    redirected,
  ]);
  // The tab shows how many sessions want attention and what the centre
  // shows. After the address effect: the title belongs to the new entry; set
  // before the push, the entry left would keep it in the browser's history.
  useAttentionBadge(
    sessions,
    egressAsks.asks.length,
    view === "session"
      ? selected && titleOf(selected)
      : t(PAGE_TITLES[view].key, { ns: PAGE_TITLES[view].ns }),
  );

  const back = selected ? () => navigate("session") : undefined;
  // Open main sessions per project, for the Projects page's refusal of a
  // delete: a child goes with its main session.
  const openSessions = useMemo(() => {
    // Hidden ones count until removed: an archive under way may still fail.
    const n: Record<string, number> = {};
    for (const s of [...sessions, ...hidden]) {
      if (isChild(s)) continue;
      n[s.projectId] = (n[s.projectId] ?? 0) + 1;
    }
    return n;
  }, [sessions, hidden]);
  const lastActivity = useMemo(() => {
    const at: Record<string, string> = {};
    for (const s of sessions)
      if (s.lastActivityAt > (at[s.projectId] ?? ""))
        at[s.projectId] = s.lastActivityAt;
    return at;
  }, [sessions]);
  const appClass = [
    "app",
    rail && !narrow ? "rail" : "",
    narrow && drawerOpen ? "nav-open" : "",
  ]
    .filter(Boolean)
    .join(" ");
  // Everything the app shows, wrapped below in the Flow chat's provider: it
  // holds the panel's state wherever a header renders its button.
  const tree = (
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
            hidden={hidden}
            projects={projects}
            selectedId={view === "session" ? selectedId : undefined}
            unitId={shownAsk?.toolId}
            onSelect={onSelect}
            onUnit={onUnit}
            onNewSession={newIn}
            onNewScratch={newScratch}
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
            onOpenSettings={() => openSettings()}
            onOpenProjects={() => navigate("projects")}
            onOpenArchived={openArchived}
            schedules={sched.schedules}
            onOpenSchedules={openSchedules}
            schedulesOpen={view === "schedules"}
            signals={sig.signals}
            onOpenSignals={openSignals}
            signalsOpen={view === "signals"}
            onOpenLogs={() => navigate("logs")}
            onOpenUsage={() => navigate("usage")}
            onOpenSystem={() => navigate("system")}
            projectsOpen={view === "projects"}
            onOpenNetwork={() => navigate("network")}
            networkOpen={view === "network"}
            networkUnseen={egressUnseen.count}
            settingsOpen={view === "settings"}
            usageOpen={view === "usage"}
            systemOpen={view === "system"}
            logsOpen={view === "logs"}
            settingsAlerts={settingsAlerts}
            asks={egressAsks.asks.length}
            // A frame later: after the closing drawer's own focus return.
            onOpenAsks={() => requestAnimationFrame(focusAskBanner)}
            projectsError={projectsError ?? error}
            onPin={actions.pin}
            onSettle={actions.settle}
            onRename={actions.rename}
            onArchive={actions.archive}
            onWarm={warm ? onWarm : undefined}
            onWarmCancel={warm ? cancelWarmView : undefined}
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
        <AskBanner asks={egressAsks.asks} onAnswered={egressAsks.drop} />
        {narrow && drawerOpen && (
          <div className="scrim" aria-hidden="true" onClick={closeDrawer} />
        )}
        <main className="main">
          {/* What is left stands without taking input while a session is on
            the stage. */}
          <StageSlot left={staged !== undefined}>
            {/* Each view has its own boundary: one that cannot render keeps
            its header (menu button), the rest of the app stays. */}
            {newOpened && (
              <ViewBoundary resetKey={newKey} hidden={onPage !== "new"}>
                <NewSession
                  key={newKey}
                  hidden={onPage !== "new"}
                  profileRev={profileRev}
                  projects={projects}
                  projectsLoaded={loaded}
                  projectsError={projectsError ?? error}
                  currentProjectId={selected?.projectId}
                  pick={newFor}
                  sessions={sessions}
                  specPick={newSpec}
                  onCreated={onCreated}
                  onAnswerLost={reload}
                  onOpenSettings={openSettings}
                  onOpenProjects={() => navigate("projects")}
                  onNewScratch={newScratch}
                  onBusy={onBusy}
                />
              </ViewBoundary>
            )}
            {onPage === "projects" && (
              <ViewBoundary>
                <ProjectsPage
                  projects={projects}
                  openSessions={openSessions}
                  lastActivity={lastActivity}
                  loaded={loaded}
                  error={projectsError ?? error}
                  onEvent={apply}
                  sandbox={sandbox}
                  onBack={back}
                />
              </ViewBoundary>
            )}
            {onPage === "settings" && (
              <ViewBoundary>
                <SettingsPage
                  sandbox={sandbox}
                  onBack={back}
                  tab={settingsTab}
                  onTab={setSettingsTab}
                  alerts={settingsAlerts}
                  connectionsRev={connectionsRev}
                  profileRev={profileRev}
                />
              </ViewBoundary>
            )}
            {onPage === "network" && (
              <ViewBoundary>
                <NetworkPage
                  projects={projects}
                  asks={egressAsks.asks}
                  onAnswered={egressAsks.drop}
                  rev={`${egressAsks.asks.length}:${egressAsks.described}:${egressUnseen.count}`}
                  onBack={back}
                />
              </ViewBoundary>
            )}
            {onPage === "archived" && (
              <ViewBoundary>
                <ArchivedPage
                  key={archivedOpen.n}
                  initialQuery={archivedOpen.query}
                  focusId={archivedOpen.id}
                  projects={projects}
                  schedules={sched.schedules}
                  rev={removedRev + flushedRev}
                  onBack={back}
                />
              </ViewBoundary>
            )}
            {onPage === "schedules" && (
              <ViewBoundary resetKey={scheduleId ?? ""}>
                {scheduleId === null ? (
                  <SchedulesPage
                    schedules={sched.schedules}
                    loaded={sched.loaded}
                    error={sched.error}
                    projects={projects}
                    sessions={sessions}
                    catalog={catalog}
                    onApply={sched.apply}
                    onRetry={() => void sched.reload()}
                    onOpen={openSchedules}
                    onBack={back}
                  />
                ) : (
                  <ScheduleDetailPage
                    key={scheduleId}
                    scheduleId={scheduleId}
                    schedules={sched.schedules}
                    loaded={sched.loaded}
                    error={sched.error}
                    projects={projects}
                    sessions={sessions}
                    catalog={catalog}
                    onApply={sched.apply}
                    onRetry={() => void sched.reload()}
                    onList={() => openSchedules()}
                    onOpenSession={onSelect}
                    onOpenArchived={(id) => openArchived({ id })}
                    onBack={back}
                  />
                )}
              </ViewBoundary>
            )}
            {onPage === "signals" && (
              <ViewBoundary resetKey={signalId ?? ""}>
                {signalId === null ? (
                  <SignalsPage
                    signals={sig.signals}
                    loaded={sig.loaded}
                    error={sig.error}
                    projects={projects}
                    onReload={() => void sig.reload()}
                    onOpen={openSignals}
                    onOpenSession={onSelect}
                    onBack={back}
                  />
                ) : (
                  <SignalDetailPage
                    key={signalId}
                    signalId={signalId}
                    signals={sig.signals}
                    loaded={sig.loaded}
                    error={sig.error}
                    projects={projects}
                    onReload={() => void sig.reload()}
                    onList={() => openSignals()}
                    onOpenSession={onSelect}
                    onBack={back}
                  />
                )}
              </ViewBoundary>
            )}
            {onPage === "logs" && (
              <ViewBoundary>
                <LogPage projects={projects} logRev={logRev} onBack={back} />
              </ViewBoundary>
            )}
            {onPage === "usage" && (
              <ViewBoundary>
                <UsagePage onBack={back} />
              </ViewBoundary>
            )}
            {onPage === "system" && (
              <ViewBoundary>
                <SystemPage onBack={back} />
              </ViewBoundary>
            )}
          </StageSlot>
          {/* The session stays mounted under a page: its draft, terminal and
            stream survive a look at Projects or Settings. One on the stage
            stands beside the one it takes over from, by its id: taking over
            mounts nothing anew. */}
          <OpenUnit.Provider value={onUnit}>
            <OpenSession.Provider value={onSelect}>
              <MainSession.Provider value={mainOf}>
                <SessionByShort.Provider value={byShort}>
                  <ListedSession.Provider value={listedSession}>
                    {[base, mounted(staged)].map(
                      (at) =>
                        at && (
                          <StageSlot
                            key={at.session.id}
                            left={
                              staged !== undefined && at.session.id !== staged
                            }
                          >
                            <SessionSlot
                              session={at.session}
                              main={at.main}
                              sessions={sessions}
                              projects={projects}
                              staged={at.session.id === staged}
                              hidden={
                                at.session.id !== staged && onPage !== "session"
                              }
                              reveal={
                                at.session.id === selectedId
                                  ? shownAsk
                                  : undefined
                              }
                              asking={
                                actions.asking?.sessionId === at.session.id
                                  ? actions.asking
                                  : undefined
                              }
                              onConfirmArchive={confirmArchive}
                              onCancelArchive={cancelArchive}
                              startNew={startNew}
                              setStatus={setStatus}
                              setSeen={setSeen}
                              patch={patch}
                              dropDraft={dropDraft}
                              onReady={onReady}
                              sandbox={sandbox}
                              catalog={catalog}
                              EventSource={EventSource}
                              echo={
                                echoFor?.sessionId === at.session.id
                                  ? echoFor.echo
                                  : undefined
                              }
                              draft={drafts[at.session.id]}
                              firstPending={firstPending.has(at.session.id)}
                              previewAsk={
                                previewAsk?.sessionId === at.session.id
                                  ? previewAsk.ask
                                  : undefined
                              }
                              onPreviewAskDone={onPreviewAskDone}
                            />
                          </StageSlot>
                        ),
                    )}
                  </ListedSession.Provider>
                </SessionByShort.Provider>
              </MainSession.Provider>
            </OpenSession.Provider>
          </OpenUnit.Provider>
          {base || onPage !== "session" ? null : (
            <section className="view" aria-label={t("session")}>
              <header className="hdr">
                <MenuButton />
                <span className="hdr-spacer" />
                <div className="hdr-icons">
                  <ChatButton />
                </div>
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
  return (
    <ChatProvider
      chats={chats}
      listed={listed}
      projects={projects}
      onSelect={onSelect}
      openArchived={openArchived}
      EventSource={EventSource}
    >
      {tree}
    </ChatProvider>
  );
}

// SessionSlot is the place of one mounted session in the centre, with all that
// goes by its id: while another one takes over, two of them stand. Memoised:
// the one left is not rendered again for the stage, in the very commits the
// owner waits for.
const SessionSlot = memo(function SessionSlot({
  session,
  sessions,
  projects,
  staged,
  hidden,
  reveal,
  asking,
  startNew,
  setStatus,
  setSeen,
  patch,
  dropDraft,
  onReady,
  ...view
}: {
  session: SessionSummary;
  sessions: SessionSummary[];
  projects: readonly Project[];
  staged: boolean;
  hidden: boolean;
  reveal: Reveal | undefined;
  // This session's archive asks.
  asking: ReturnType<typeof useSessionActions>["asking"] | undefined;
  onConfirmArchive: () => void;
  onCancelArchive: () => void;
  startNew: (projectId?: string, spec?: Omit<SpecPick, "seq">) => void;
  setStatus: (id: string, status: SessionStatus) => void;
  setSeen: (id: string) => void;
  patch: (id: string, fields: SessionPatch) => void;
  dropDraft: (id: string) => void;
  onReady: (id: string) => void;
} & Pick<
  Parameters<typeof SessionView>[0],
  | "main"
  | "sandbox"
  | "catalog"
  | "EventSource"
  | "echo"
  | "draft"
  | "firstPending"
  | "previewAsk"
  | "onPreviewAskDone"
>) {
  const { t } = useTranslation("shell");
  const titleOf = useSessionTitle();
  const { id, projectId } = session;
  // The main session's children, the oldest first: a card must not move while
  // it is answered.
  const started = useMemo(
    () =>
      sessions
        .filter((s) => isChild(s) && s.parentId === id)
        .sort(
          (a, b) =>
            Date.parse(a.createdAt) - Date.parse(b.createdAt) ||
            a.id.localeCompare(b.id),
        ),
    [sessions, id],
  );
  // The specs and builds around the session.
  const links = useMemo(
    () => specLinks(session, sessions),
    [session, sessions],
  );
  // Never shown, it reports no status: the app's stream has it too.
  const shown = useRef(false);
  useLayoutEffect(() => {
    if (!staged) shown.current = true;
  }, [staged]);
  const onStatus = useCallback(
    (status: SessionStatus) => {
      if (shown.current) setStatus(id, status);
    },
    [id, setStatus],
  );
  const onFilled = useCallback(() => onReady(id), [id, onReady]);
  const onDraftTaken = useCallback(() => dropDraft(id), [id, dropDraft]);
  const onSeen = useCallback(() => setSeen(id), [id, setSeen]);
  const onUpdated = useCallback(
    (fields: SessionPatch) => patch(id, fields),
    [id, patch],
  );
  // A spec session's Build step, and a built spec's revise: New session
  // on its project, this spec picked.
  const onBuild = useCallback(
    (spec: string, way: BuildWay) => startNew(projectId, { id: spec, as: way }),
    [startNew, projectId],
  );
  const onRevise = useCallback(
    (spec: string) => startNew(projectId, { id: spec, as: "revise" }),
    [startNew, projectId],
  );
  const project = projects.find((p) => p.id === projectId);
  return (
    <ViewBoundary
      name={t("session")}
      hidden={hidden || staged}
      // An archive from the sidebar asks here: a view that cannot
      // render still asks, so its session can still be archived.
      extra={
        asking && (
          <ArchiveConfirm
            title={titleOf(session)}
            check={asking.check}
            noRepos={session.repos.length === 0}
            onConfirm={view.onConfirmArchive}
            onCancel={view.onCancelArchive}
          />
        )
      }
    >
      <RevealContext.Provider value={reveal}>
        <SessionView
          {...view}
          session={session}
          sessions={sessions}
          started={started}
          links={links}
          onBuild={onBuild}
          onRevise={onRevise}
          projectName={project?.name}
          projectScratch={project !== undefined && isScratch(project)}
          toldRepos={toldRepos(project, session)}
          onStatus={onStatus}
          onSeen={onSeen}
          onUpdated={onUpdated}
          archiveAsk={asking?.check}
          hidden={hidden}
          staged={staged}
          onReady={onFilled}
          onDraftTaken={onDraftTaken}
        />
      </RevealContext.Provider>
    </ViewBoundary>
  );
});

// StageSlot holds what stands in the centre, without a box of its own. left:
// another session is on the stage, this takes no input. Told after the commit,
// still before the paint: it costs a style pass over all of it, for nothing
// when the stage ends in that very commit.
function StageSlot({ left, children }: { left: boolean; children: ReactNode }) {
  const slot = useRef<HTMLDivElement>(null);
  const [told, setTold] = useState(false);
  useEffect(() => {
    // eslint-disable-next-line react-hooks/set-state-in-effect
    setTold(left);
  }, [left]);
  const inert = left && told;
  useEffect(() => {
    // Inert content keeps no focus; not every browser takes it away.
    const at = document.activeElement;
    if (inert && at instanceof HTMLElement && slot.current?.contains(at))
      at.blur();
  }, [inert]);
  return (
    <div ref={slot} className="stage-slot" inert={inert}>
      {children}
    </div>
  );
}

// inComposer: the focus is in a text box of the centre that takes input.
function inComposer(): boolean {
  const at = document.activeElement;
  return (
    at instanceof HTMLTextAreaElement &&
    at.closest(".main") !== null &&
    at.closest("[inert]") === null
  );
}

// focusMenu puts the focus on the shown view's menu button.
function focusMenu(): void {
  document.querySelector<HTMLElement>(".view:not([hidden]) .menu-btn")?.focus();
}

// readPreviewQuery reads ?preview=<host label>&to=<path>: the session's
// short id and the port of the label (preview-<short>-<port>), the path the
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
