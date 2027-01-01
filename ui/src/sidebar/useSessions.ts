import { useCallback, useEffect, useMemo, useRef, useState } from "react";

import {
  errorCode,
  getSandbox,
  listProjects,
  listSessions,
  streamAppEvents,
  type EventSourceCtor,
} from "../api";
import type {
  AppEvent,
  ErrorCode,
  Project,
  Sandbox,
  SessionStatus,
  SessionSummary,
} from "../api/types.gen";

// The fields of a session the owner changes with updateSession.
export type SessionPatch = Partial<
  Pick<
    SessionSummary,
    | "title"
    | "titlePending"
    | "model"
    | "effort"
    | "mode"
    | "pinned"
    | "settled"
  >
>;

const keysOf = (p: SessionPatch) => Object.keys(p) as (keyof SessionPatch)[];

// The fields of a project the owner's own request sets (updateProject,
// addProjectRepo, removeProjectRepo); a rename or an added repository also
// turns a scratch project standard (kind).
type ProjectField = "name" | "defaultModel" | "color" | "repos" | "kind";

// sameField: a project field holds the same value in both (an absent kind is
// the same as another absent one); repositories are the same when their ids
// are, in the same order.
function sameField(f: ProjectField, a: unknown, b: unknown): boolean {
  if (f !== "repos") return a === b;
  const ids = (v: unknown) =>
    (v as Project["repos"] | undefined)?.map((r) => r.id).join("\n");
  return ids(a) === ids(b);
}

// Answer is the answer to the owner's own request as an event. set names the
// project fields that request set; an answer applies only those. was holds
// the value each set field had in the list when the request was sent.
export type Answer = AppEvent & {
  set?: readonly ProjectField[];
  was?: Partial<Pick<Project, ProjectField>>;
};

interface Lists {
  sessions: SessionSummary[];
  projects: Project[];
  // sandbox is the one sandbox all projects run in; undefined until read.
  sandbox?: Sandbox;
}

function upsert<T extends { id: string }>(list: T[], item: T): T[] {
  const i = list.findIndex((x) => x.id === item.id);
  return i < 0 ? [...list, item] : list.map((x, j) => (j === i ? item : x));
}

// applyAppEvent changes the lists by one /api/events frame; kinds the
// sidebar does not show leave them as they are.
export function applyAppEvent(lists: Lists, e: AppEvent): Lists {
  switch (e.kind) {
    case "session.updated":
      return e.session
        ? { ...lists, sessions: upsert(lists.sessions, e.session) }
        : lists;
    case "session.removed":
      return {
        ...lists,
        sessions: lists.sessions.filter((s) => s.id !== e.sessionId),
      };
    case "project.updated":
      return e.project
        ? { ...lists, projects: upsert(lists.projects, e.project) }
        : lists;
    case "project.removed":
      return {
        ...lists,
        projects: lists.projects.filter((p) => p.id !== e.projectId),
      };
    case "sandbox.updated":
      return e.sandbox ? { ...lists, sandbox: e.sandbox } : lists;
    default:
      return lists;
  }
}

// applyAnswer changes the lists by the answer to the owner's own request.
// An answer is no event: one that comes back after the stream has shown a
// newer state must not set it back. So a project or session already known is
// left as the stream keeps it (a creation's answer only adds it), a change's
// answer (e.set) for a project no longer listed adds nothing, and removals
// are applied as they are (they cannot be stale). A known project takes only
// the fields the request set (e.set; none named: the name) from the answer:
// what the owner set shows at once. The rest of the answer may be older than
// the stream (another tab's change, the setup state) and is left alone. The
// sandbox never comes from an answer, only from the stream. A set
// field whose value in the list is no longer the one it had when the request
// was sent (e.was) has been changed by the stream meanwhile: the stream's
// value stays.
export function applyAnswer(lists: Lists, e: Answer): Lists {
  switch (e.kind) {
    case "project.updated": {
      const answer = e.project;
      if (!lists.projects.some((p) => p.id === e.projectId)) {
        return e.set ? lists : applyAppEvent(lists, e);
      }
      if (!answer) return lists;
      const set = e.set ?? ["name"];
      const was = e.was ?? {};
      const taken = (p: Project) =>
        set.filter(
          (f) =>
            !sameField(f, p[f], answer[f]) &&
            (was[f] === undefined || sameField(f, p[f], was[f])),
        );
      const known = lists.projects.find((p) => p.id === e.projectId);
      if (!known || taken(known).length === 0) return lists;
      return {
        ...lists,
        projects: lists.projects.map((p) => {
          if (p.id !== e.projectId) return p;
          // One field at a time; color is optional, the others are not.
          const next = { ...p };
          for (const f of taken(p)) Object.assign(next, { [f]: answer[f] });
          return next;
        }),
      };
    }
    case "session.updated":
      return !e.session || lists.sessions.some((s) => s.id === e.session?.id)
        ? lists
        : applyAppEvent(lists, e);
    case "project.removed":
    case "session.removed":
      return applyAppEvent(lists, e);
    default:
      return lists;
  }
}

export interface SessionsState extends Lists {
  // The first load has answered (with lists or an error).
  loaded: boolean;
  // reads counts the loads whose lists were applied: a failed or superseded
  // one does not count. A missing session is known missing only after one.
  reads: number;
  // error is the session list's load failure, projectsError the project
  // list's: the sidebar works without projects, the Projects page does not.
  error: ErrorCode | null;
  projectsError: ErrorCode | null;
  // profileRev counts the stream's profile.updated frames (they carry no
  // profile): a change tells profile readers to read it again.
  profileRev: number;
  // connectionsRev counts connections.updated frames (no payload either):
  // the Settings page and the project form read the connections again.
  connectionsRev: number;
  // setStatus applies a session.status from the session's own stream.
  setStatus: (sessionId: string, status: SessionStatus) => void;
  // apply changes the lists by an answer of the owner's own request, without
  // waiting for the stream to echo it (applyAnswer).
  apply: (e: Answer) => void;
  setSeen: (sessionId: string) => void;
  // patch sets fields of a session. before: the server has not answered yet,
  // these are the fields' old values. The function it returns puts them back
  // after a failure, but only where the stream, a load or a later change has
  // not set the field since.
  patch: (
    sessionId: string,
    fields: SessionPatch,
    before?: SessionPatch,
  ) => () => void;
  // hide takes a session out of the returned sessions until unhide (an
  // archive the owner can still undo); a reload does not bring it back.
  hide: (sessionId: string) => void;
  unhide: (sessionId: string) => void;
  // hidden is the sessions hide took out, while they still exist: an open
  // session stays shown until its archive is sent.
  hidden: SessionSummary[];
  // removedRev counts the stream's session.removed frames: a list of
  // archived sessions reads itself again.
  removedRev: number;
  // removed holds every session a session.removed (frame or answer) took
  // away since the page loaded: gone for good, not just missing from a load.
  removed: ReadonlySet<string>;
  // logRev counts log.recorded frames: an open log page reads the records
  // above its newest. It changes at most once per LOG_COMMIT_MS.
  logRev: number;
  // reload asks for both lists again; it settles when they are applied.
  reload: () => Promise<void>;
}

// StreamFollower hears the app stream useSessions holds: every frame, and
// every (re)open (the stream has no replay: a follower reads its list again).
export interface StreamFollower {
  onEvent: (e: AppEvent) => void;
  onOpen: () => void;
}

const noneHidden: ReadonlySet<string> = new Set();

// withoutHidden drops a removed session from the hidden set: it is gone for
// good, its id must not hide a later one.
function withoutHidden(
  hidden: ReadonlySet<string>,
  e: AppEvent,
): ReadonlySet<string> {
  if (e.kind !== "session.removed" || !e.sessionId) return hidden;
  if (!hidden.has(e.sessionId)) return hidden;
  const next = new Set(hidden);
  next.delete(e.sessionId);
  return next;
}

const empty: Lists = { sessions: [], projects: [] };

// LOG_COMMIT_MS is how often log.recorded frames reach logRev at most.
export const LOG_COMMIT_MS = 500;

// The wait before a failed load is tried again, doubling up to the max.
export const RETRY_BASE_MS = 1000;
const RETRY_MAX_MS = 30_000;

// A change made while a load is under way, applied again on top of its
// answer: a stream event, or an answer of the owner's own request.
type Change = { e: Answer; answer: boolean };

const replayChange = (lists: Lists, c: Change) =>
  c.answer ? applyAnswer(lists, c.e) : applyAppEvent(lists, c.e);

// useSessions keeps the session and project lists and the sandbox: loaded on mount and on
// every (re)open of /api/events (it has no replay), changed by its events in
// between. Events that arrive while a load is under way are applied again on
// top of its answer; only the newest of overlapping loads counts. also: a
// list kept elsewhere that follows the same stream (the app opens one).
export function useSessions(
  EventSource?: EventSourceCtor,
  also?: StreamFollower,
): SessionsState {
  const follower = useRef(also);
  useEffect(() => {
    follower.current = also;
  });
  const [lists, setLists] = useState<Lists>(empty);
  const [loaded, setLoaded] = useState(false);
  const [reads, setReads] = useState(0);
  const [error, setError] = useState<ErrorCode | null>(null);
  const [projectsError, setProjectsError] = useState<ErrorCode | null>(null);
  const [profileRev, setProfileRev] = useState(0);
  const [connectionsRev, setConnectionsRev] = useState(0);
  const [removedRev, setRemovedRev] = useState(0);
  const [removed, setRemoved] = useState<ReadonlySet<string>>(noneHidden);
  // The same ids, readable before the next render.
  const gone = useRef(new Set<string>());
  const addRemoved = useCallback((id: string | undefined) => {
    if (!id) return;
    gone.current.add(id);
    setRemoved((r) => (r.has(id) ? r : new Set(r).add(id)));
  }, []);
  const [logRev, setLogRev] = useState(0);
  // Kept apart from the lists: a load replaces those, not this.
  const [hidden, setHidden] = useState<ReadonlySet<string>>(noneHidden);
  const generation = useRef(0);
  // Changes since the newest load started; null while no load is under way.
  const during = useRef<Change[] | null>(null);
  // Per session the old values of what patch set ahead of the server's
  // answer, oldest first. What the server says of the session (a frame, a
  // load) ends them.
  const unanswered = useRef(new Map<string, SessionPatch[]>());
  // A load that failed, or only its projects or sandbox, is tried again after
  // retryWait (doubling up to RETRY_MAX_MS): the stream reopens only after a
  // drop, a list that failed on an open stream would stay empty. Any load
  // cancels the pending retry.
  const retryTimer = useRef<ReturnType<typeof setTimeout> | null>(null);
  const retryWait = useRef(RETRY_BASE_MS);
  const live = useRef(false);

  const reload = useCallback(function load(): Promise<void> {
    const gen = ++generation.current;
    during.current = [];
    if (retryTimer.current !== null) clearTimeout(retryTimer.current);
    retryTimer.current = null;
    const retryLater = () => {
      if (!live.current) return;
      retryTimer.current = setTimeout(() => void load(), retryWait.current);
      retryWait.current = Math.min(retryWait.current * 2, RETRY_MAX_MS);
    };
    // The sidebar works without project names; the failure is kept for the
    // Projects page, which must not show "no projects" for it.
    let projectsFailed: ErrorCode | null = null;
    const projects = listProjects().then(
      (list) => list.items,
      (err: unknown) => {
        projectsFailed = errorCode(err);
        return null;
      },
    );
    // A sandbox that cannot be read keeps the state known so far.
    const sandbox = getSandbox().catch(() => null);
    return Promise.all([listSessions(), projects, sandbox]).then(
      ([sessions, projectItems, sandboxNow]) => {
        if (gen !== generation.current) return;
        const replay = during.current ?? [];
        during.current = null;
        unanswered.current.clear();
        setLists((prev) =>
          replay.reduce(replayChange, {
            sessions: sessions.items,
            projects: projectItems ?? prev.projects,
            sandbox: sandboxNow ?? prev.sandbox,
          }),
        );
        setError(null);
        setProjectsError(projectsFailed);
        setLoaded(true);
        setReads((n) => n + 1);
        if (projectItems === null || sandboxNow === null) retryLater();
        else retryWait.current = RETRY_BASE_MS;
      },
      (err: unknown) => {
        if (gen !== generation.current) return;
        during.current = null;
        setError(errorCode(err));
        setLoaded(true);
        retryLater();
      },
    );
  }, []);

  // log.recorded frames since the last commit to logRev.
  const logPending = useRef(0);
  const logTimer = useRef<ReturnType<typeof setTimeout> | null>(null);
  useEffect(
    () => () => {
      if (logTimer.current !== null) clearTimeout(logTimer.current);
      logTimer.current = null;
    },
    [],
  );

  useEffect(() => {
    live.current = true;
    const mountGen = generation.current + 1;
    void reload();
    const close = streamAppEvents({
      EventSource,
      onOpen: () => {
        // The first open while the mount's load is still out: that load
        // replays the frames from here on, a second one would only repeat it.
        if (!(generation.current === mountGen && during.current !== null)) {
          void reload();
        }
        follower.current?.onOpen();
      },
      onEvent: (e) => {
        follower.current?.onEvent(e);
        // The frame carries no profile: readers fetch it again.
        if (e.kind === "profile.updated") setProfileRev((r) => r + 1);
        if (e.kind === "connections.updated") {
          setConnectionsRev((r) => r + 1);
        }
        if (e.kind === "session.updated" && e.session) {
          unanswered.current.delete(e.session.id);
        }
        if (e.kind === "session.removed") {
          if (e.sessionId) unanswered.current.delete(e.sessionId);
          setRemovedRev((r) => r + 1);
          addRemoved(e.sessionId);
        }
        if (e.kind === "log.recorded") {
          logPending.current += 1;
          // Committed once per LOG_COMMIT_MS: a busy log must not render the
          // whole app on every frame.
          if (logTimer.current === null) {
            logTimer.current = setTimeout(() => {
              logTimer.current = null;
              setLogRev(logPending.current);
            }, LOG_COMMIT_MS);
          }
          // Nothing in the lists changes.
          return;
        }
        during.current?.push({ e, answer: false });
        setLists((prev) => applyAppEvent(prev, e));
        setHidden((h) => withoutHidden(h, e));
      },
    });
    return () => {
      live.current = false;
      if (retryTimer.current !== null) clearTimeout(retryTimer.current);
      retryTimer.current = null;
      close();
    };
  }, [EventSource, reload, addRemoved]);

  const setStatus = useCallback(
    (sessionId: string, status: SessionStatus) =>
      setLists((prev) => ({
        ...prev,
        sessions: prev.sessions.map((s) =>
          s.id === sessionId && s.status !== status ? { ...s, status } : s,
        ),
      })),
    [],
  );

  const apply = useCallback(
    (e: Answer) => {
      // Started here and removed before its answer came.
      if (e.kind === "session.updated" && gone.current.has(e.sessionId ?? ""))
        return;
      during.current?.push({ e, answer: true });
      setLists((prev) => applyAnswer(prev, e));
      setHidden((h) => withoutHidden(h, e));
      if (e.kind === "session.removed") addRemoved(e.sessionId);
    },
    [addRemoved],
  );

  const hide = useCallback(
    (sessionId: string) =>
      setHidden((h) => (h.has(sessionId) ? h : new Set(h).add(sessionId))),
    [],
  );
  const unhide = useCallback(
    (sessionId: string) =>
      setHidden((h) => {
        if (!h.has(sessionId)) return h;
        const next = new Set(h);
        next.delete(sessionId);
        return next;
      }),
    [],
  );
  const sessions = useMemo(
    () =>
      hidden.size === 0
        ? lists.sessions
        : lists.sessions.filter((s) => !hidden.has(s.id)),
    [lists.sessions, hidden],
  );
  const hiddenSessions = useMemo(
    () =>
      hidden.size === 0 ? [] : lists.sessions.filter((s) => hidden.has(s.id)),
    [lists.sessions, hidden],
  );

  // setSeen clears a session's unseen mark once the owner has seen it, before
  // the stream's session.updated says so.
  const setSeen = useCallback(
    (sessionId: string) =>
      setLists((prev) =>
        prev.sessions.some((s) => s.id === sessionId && s.unseen)
          ? {
              ...prev,
              sessions: prev.sessions.map((s) =>
                s.id === sessionId ? { ...s, unseen: false } : s,
              ),
            }
          : prev,
      ),
    [],
  );

  // patch applies the fields the owner just changed (the answer of an update):
  // only those, so an older answer cannot set back a newer status.
  const patch = useCallback(
    (sessionId: string, fields: SessionPatch, before?: SessionPatch) => {
      const set = (f: SessionPatch) =>
        setLists((prev) => ({
          ...prev,
          sessions: prev.sessions.map((s) =>
            s.id === sessionId ? { ...s, ...f } : s,
          ),
        }));
      set(fields);
      const open = unanswered.current.get(sessionId) ?? [];
      if (!before) {
        for (const b of open) {
          for (const k of keysOf(fields)) delete b[k];
        }
        return () => undefined;
      }
      const mine = { ...before };
      unanswered.current.set(sessionId, [...open, mine]);
      return () => {
        const all = unanswered.current.get(sessionId) ?? [];
        const at = all.indexOf(mine);
        if (at < 0) return;
        const later = all.slice(at + 1);
        unanswered.current.set(sessionId, [...all.slice(0, at), ...later]);
        const back = { ...mine };
        for (const k of keysOf(mine)) {
          // A later change holds the field: should that one fail too, it is
          // this one's old value that comes back.
          const next = later.find((b) => k in b);
          if (!next) continue;
          Object.assign(next, { [k]: mine[k] });
          delete back[k];
        }
        set(back);
      };
    },
    [],
  );

  return {
    ...lists,
    sessions,
    loaded,
    reads,
    error,
    projectsError,
    profileRev,
    connectionsRev,
    setStatus,
    setSeen,
    patch,
    hide,
    unhide,
    hidden: hiddenSessions,
    removedRev,
    removed,
    logRev,
    apply,
    reload,
  };
}
