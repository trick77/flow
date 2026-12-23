import { useCallback, useEffect, useRef, useState } from "react";

import { errorCode, getSession } from "../api";
import type { ErrorCode, Worktree } from "../api/types.gen";
import type { RepoEntry } from "./Header";
import { lastRead, useReadState, type ReadState } from "./lastRead";

// TOUCH_MS: an open panel reads again at most this often while calls change
// files, at the window's end so the last change shows.
export const TOUCH_MS = 2000;

// useDiffPanel is a session view's review panel state: the worktrees it
// lists, the repository shown and when both are read again (a turn's end,
// the sandbox coming up; while shown also a call that may have changed
// files, the terminal closing, the tab shown again: there is no refresh
// button). The view owns whether the panel shows (open, show); the main
// session's view and a child's get the same panel this way.
export function useDiffPanel({
  sessionId,
  sessionRepos,
  turnOpen,
  warm,
  touches,
  terminalOpen = false,
  viewShown = true,
  open,
  show,
}: {
  sessionId: string;
  // The session's repository names, listed until the worktrees are read.
  sessionRepos: string[];
  turnOpen: boolean;
  warm: boolean;
  // Changes with each thing that may have changed files (Folded.fileTouches,
  // a background task ending, a session working in these worktrees).
  touches: string;
  // The view's terminal drawer: what is done there has no event.
  terminalOpen?: boolean;
  // viewShown: the view is on screen (a page over it hides it). Hidden, an
  // open panel reads nothing by itself; shown again, it reads once.
  viewShown?: boolean;
  open: boolean;
  show: (open: boolean) => void;
}) {
  const [diffRepo, setDiffRepo] = useState<string | undefined>();
  // pending: a files card's repository the worktrees did not list when it
  // was clicked (from: that read).
  const [pending, setPending] = useState<
    { repo: string; from: SessionDetail } | undefined
  >();
  const [rev, setRev] = useState(0);
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  // Any read covers a window under way: it is dropped.
  const refresh = useCallback(() => {
    clearTimeout(timer.current);
    timer.current = undefined;
    setRev((r) => r + 1);
  }, []);
  const live = open && viewShown;
  const wasOpen = useRef(turnOpen);
  useEffect(() => {
    if (wasOpen.current && !turnOpen) refresh();
    wasOpen.current = turnOpen;
  }, [turnOpen, refresh]);
  const wasWarm = useRef(warm);
  useEffect(() => {
    if (warm && !wasWarm.current) refresh();
    wasWarm.current = warm;
  }, [warm, refresh]);
  // Things that may have changed files: one read per window while shown.
  const lastTouches = useRef(touches);
  useEffect(() => {
    if (touches === lastTouches.current) return;
    lastTouches.current = touches;
    if (!live || timer.current !== undefined) return;
    timer.current = setTimeout(() => {
      timer.current = undefined;
      setRev((r) => r + 1);
    }, TOUCH_MS);
  }, [touches, live]);
  // Closed or hidden (or gone), a pending read is dropped: opening reads
  // anyway, showing the view again too.
  useEffect(() => {
    if (live) return;
    clearTimeout(timer.current);
    timer.current = undefined;
  }, [live]);
  useEffect(() => () => clearTimeout(timer.current), []);
  const wasShown = useRef(viewShown);
  useEffect(() => {
    if (viewShown && !wasShown.current && open) refresh();
    wasShown.current = viewShown;
  }, [viewShown, open, refresh]);
  const wasTerminal = useRef(terminalOpen);
  useEffect(() => {
    if (wasTerminal.current && !terminalOpen && live) refresh();
    wasTerminal.current = terminalOpen;
  }, [terminalOpen, live, refresh]);
  // Back to the tab: changes made meanwhile (another session, elsewhere).
  useEffect(() => {
    if (!live) return;
    const onShow = () => {
      if (document.visibilityState === "visible") refresh();
    };
    document.addEventListener("visibilitychange", onShow);
    return () => document.removeEventListener("visibilitychange", onShow);
  }, [live, refresh]);
  const detail = useSessionDetail(sessionId, rev);
  // opener: the files card that opened the panel gets the focus back.
  const opener = useRef<HTMLElement | null>(null);

  const pendingId =
    pending === undefined
      ? undefined
      : detail.worktrees?.find((w) => w.repo === pending.repo)?.repoId;
  // The card's repository waits for the read after the click; a read that
  // still lacks it (or fails) ends the wait: the panel's pick, its error.
  const waiting =
    pending !== undefined && pendingId === undefined && detail === pending.from;

  // settle: a resolved card's repository stays the panel's pick.
  const settle = () => {
    if (pendingId !== undefined) setDiffRepo(pendingId);
    setPending(undefined);
  };
  // forget: the panel was opened or left some other way than by a card.
  const forget = () => {
    opener.current = null;
    settle();
  };
  const toggle = () => {
    forget();
    if (!open) refresh();
    show(!open);
  };
  const pickRepo = (repoId: string) => {
    setPending(undefined);
    setDiffRepo(repoId);
  };
  const openRepo = (repoId: string) => {
    opener.current = null;
    pickRepo(repoId);
    if (!open) refresh();
    show(true);
  };
  // The repository the panel shows: its pick, else the first (ReviewPanel's
  // fallback).
  const shownId =
    pendingId ??
    (
      detail.worktrees?.find((w) => w.repoId === diffRepo) ??
      detail.worktrees?.[0]
    )?.repoId;
  // A files card names its repository. The card of the repository an open
  // panel shows closes it; any other opens the panel on its own. One the
  // worktrees do not list yet (added this turn, read before it) waits for
  // the next read, which the refresh asks for; the panel's own pick does not
  // stand in meanwhile.
  // card: the card's button, which gets the focus back (WebKit focuses no
  // button on a click, document.activeElement would be something else).
  const openDiff = (repo: string, card: HTMLElement) => {
    const w = detail.worktrees?.find((w) => w.repo === repo);
    // A card the worktrees do not list shows nothing of its own: unread (a
    // failed read), or still missing after the read its click asked for.
    const shows = w
      ? w.repoId === shownId
      : !detail.worktrees || pending?.repo === repo;
    if (open && !waiting && shows) {
      forget();
      show(false);
      card.focus();
      return;
    }
    if (w) {
      openRepo(w.repoId);
    } else {
      setPending({ repo, from: detail });
      refresh();
      show(true);
    }
    opener.current = card;
  };
  const openDiffNow = useRef(openDiff);
  useEffect(() => {
    openDiffNow.current = openDiff;
  });
  // Stable: a new value would re-render every files card on each render.
  const openDiffStable = useCallback(
    (repo: string, card: HTMLElement) => openDiffNow.current(repo, card),
    [],
  );
  // close hides the panel; the focus goes back to the card that opened it,
  // else to what the view names (back).
  const close = (back: () => void) => {
    const card = opener.current;
    forget();
    show(false);
    if (card?.isConnected) card.focus();
    else back();
  };

  const repos: RepoEntry[] = detail.worktrees
    ? detail.worktrees.map((w) => ({
        repoId: w.repoId,
        name: w.repo,
        path: w.path,
      }))
    : sessionRepos.map((name) => ({ name }));

  return {
    repos,
    toggle,
    openRepo,
    openDiff: openDiffStable,
    forget,
    close,
    // The ReviewPanel's props of this state.
    panel: {
      worktrees: waiting ? undefined : detail.worktrees,
      worktreesError: detail.worktrees ? undefined : detail.error,
      repoId: pendingId ?? diffRepo,
      onRepo: pickRepo,
      rev,
      onRefresh: refresh,
    },
  };
}

interface SessionDetail {
  worktrees?: Worktree[];
  error?: ErrorCode;
}

// The last worktrees per session.
const worktreeReads = lastRead<Worktree[]>({ sessionOf: (key) => key });

const readWorktrees = async (sessionId: string) =>
  (await getSession(sessionId)).worktrees ?? [];

// warmDetail reads the worktrees ahead of the view that shows them.
export function warmDetail(sessionId: string): void {
  worktreeReads.once(sessionId, () => readWorktrees(sessionId));
}

export function useDetailReadState(sessionId: string): ReadState {
  return useReadState(worktreeReads, sessionId);
}

// useSessionDetail reads the session's worktrees (getSession), again when
// rev changes; until the first read those of an earlier view. A failure
// leaves the last ones (or none) and its code. Each read gives a new object:
// a files card waiting for the next read tells it by that.
function useSessionDetail(sessionId: string, rev: number): SessionDetail {
  const [state, setState] = useState<SessionDetail>(() => ({
    worktrees: worktreeReads.get(sessionId),
  }));
  // One read ahead may answer after the mount, before this view's own read.
  const read = useReadState(worktreeReads, sessionId);
  if (state.worktrees === undefined && read === "answered") {
    const worktrees = worktreeReads.get(sessionId);
    if (worktrees) setState({ worktrees });
  }
  useEffect(() => {
    let live = true;
    const known = worktreeReads.ticket(sessionId);
    readWorktrees(sessionId).then(
      (answer) => {
        if (!live) return;
        setState({
          worktrees: known() ? worktreeReads.put(sessionId, answer) : answer,
        });
      },
      (err: unknown) => {
        if (!live) return;
        if (known()) worktreeReads.fail(sessionId);
        setState((p) => ({ ...p, error: errorCode(err) }));
      },
    );
    return () => {
      live = false;
    };
  }, [sessionId, rev]);
  return state;
}
