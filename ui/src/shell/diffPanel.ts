import { useCallback, useEffect, useRef, useState } from "react";

import { errorCode, getSession } from "../api";
import type { ErrorCode, Worktree } from "../api/types.gen";
import type { RepoEntry } from "./Header";

// useDiffPanel is a session view's review panel state: the worktrees it
// lists, the repository shown and when both are read again (the refresh
// button, a turn's end, the sandbox coming up). The view owns whether the
// panel shows (open, show); the main session's view and a child's get the
// same panel this way.
export function useDiffPanel({
  sessionId,
  sessionRepos,
  turnOpen,
  warm,
  open,
  show,
}: {
  sessionId: string;
  // The session's repository names, listed until the worktrees are read.
  sessionRepos: string[];
  turnOpen: boolean;
  warm: boolean;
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
  const refresh = useCallback(() => setRev((r) => r + 1), []);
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
  // A files card names its repository. One the worktrees do not list yet
  // (added this turn, read before it) waits for the next read, which the
  // refresh asks for; the panel's own pick does not stand in meanwhile.
  // card: the card's button, which gets the focus back (WebKit focuses no
  // button on a click, document.activeElement would be something else).
  const openDiff = (repo: string, card: HTMLElement) => {
    const w = detail.worktrees?.find((w) => w.repo === repo);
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
        added: w.added,
        removed: w.removed,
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

// useSessionDetail reads the session's worktrees (getSession), again when
// rev changes; a failure leaves the last ones (or none) and its code. Each
// read gives a new object.
function useSessionDetail(sessionId: string, rev: number): SessionDetail {
  const [state, setState] = useState<SessionDetail>({});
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
