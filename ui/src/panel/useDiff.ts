import { useEffect, useRef, useState } from "react";

import { errorCode, getSessionDiff } from "../api";
import type { Diff, ErrorCode } from "../api/types.gen";

export interface DiffState {
  // The latest diff read for this repository (kept while a refresh runs).
  diff?: Diff;
  error?: ErrorCode;
  loading: boolean;
}

// useDiff reads one worktree's diff, again whenever rev changes. An answer
// for another repository, or one older than the diff shown, is dropped; an
// older rev's answer still shows while the newer read runs: reads that come
// faster than a diff takes (an open panel reads again as files change)
// would else never show one. A failed read keeps the repository's diff
// shown; the error shows only without one. Without a repoId it reads
// nothing.
export function useDiff(
  sessionId: string,
  repoId: string | undefined,
  rev: number,
): DiffState {
  const [state, setState] = useState<
    DiffState & { key?: string; rev?: number }
  >({
    loading: repoId !== undefined,
  });
  const key = repoId === undefined ? undefined : `${repoId}\n${rev}`;
  const [asked, setAsked] = useState(key);
  // A new repository or rev: loading at once, the previous diff kept only
  // for the same repository.
  if (asked !== key) {
    setAsked(key);
    const same = state.key === repoId;
    setState({
      key: state.key,
      rev: same ? state.rev : undefined,
      diff: same ? state.diff : undefined,
      loading: repoId !== undefined,
    });
  }
  // The read asked last: an answer for it ends the loading.
  const latest = useRef({ sessionId, repoId, rev });
  useEffect(() => {
    latest.current = { sessionId, repoId, rev };
  });

  useEffect(() => {
    if (repoId === undefined) return;
    // Only for the same session and repository: an answer that lands after
    // a newer rev was asked still counts.
    const mine = () =>
      latest.current.sessionId === sessionId &&
      latest.current.repoId === repoId;
    const land = (
      next: (p: DiffState & { key?: string; rev?: number }) => typeof p,
    ) =>
      setState((p) => {
        if (!mine()) return p;
        if (p.key === repoId && p.rev !== undefined && p.rev > rev) return p;
        return next(p);
      });
    getSessionDiff(sessionId, repoId).then(
      (diff) =>
        land(() => ({
          key: repoId,
          rev,
          diff: normalize(diff),
          loading: latest.current.rev !== rev,
        })),
      (err: unknown) =>
        land((p) =>
          p.key === repoId && p.diff
            ? { ...p, rev, loading: latest.current.rev !== rev }
            : { key: repoId, rev, error: errorCode(err), loading: false },
        ),
    );
  }, [sessionId, repoId, rev]);

  return { diff: state.diff, error: state.error, loading: state.loading };
}

// normalize turns null arrays into the contract's empty ones: files, which
// an older server answers for a clean worktree, and, defensively, hunks
// (no server sent null there).
function normalize(diff: Diff): Diff {
  const files = (diff.files as Diff["files"] | null) ?? [];
  return {
    ...diff,
    files: files.map((f) => ({
      ...f,
      hunks: (f.hunks as typeof f.hunks | null) ?? [],
    })),
  };
}
