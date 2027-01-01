import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { ApiError, archiveSession, errorCode, updateSession } from "../api";
import { archiveSessionPath, checkArchive } from "../api/client";
import type { ArchiveCheck, SessionUpdate } from "../api/types.gen";
import { formatNumber } from "../i18n/format";
import { failureNotice, NOTICE_MS, type Notice } from "../notify";
import { useSessionTitle } from "../shell/sessionTitle";
import { archiveGroup, buildOf } from "../shell/specs";
import { isChild } from "./group";
import type { SessionPatch, SessionsState } from "./useSessions";

// ArchiveAsk is an archive that waits for the owner's confirm: what it would
// lose, null when that could not be checked (sandbox stopped, check failed).
interface ArchiveAsk {
  sessionId: string;
  check: ArchiveCheck | null;
}

// needsConfirm: the archive would lose work, or nobody could check.
function needsConfirm(check: ArchiveCheck | null): boolean {
  return (
    check === null ||
    !check.reachable ||
    check.strayFiles > 0 ||
    check.repos.some((r) => r.changedFiles + r.unpushedCommits > 0)
  );
}

// wouldLose reads a refusal of an archive that was not confirmed: what it
// would lose (null: not checked), or undefined for any other failure.
function wouldLose(err: unknown): ArchiveCheck | null | undefined {
  if (!(err instanceof ApiError) || err.code !== "work_would_be_lost") {
    return undefined;
  }
  return err.archiveCheck ?? null;
}

// A row's action shows its notice in the app's stack: title what was done
// (or that it failed), body the session's title (or why it failed), icon
// the action's. NOTICE_MS is also how long an archive waits for an undo.
export { NOTICE_MS };

// archiveOnLeave sends a pending archive as the page goes away: a plain
// request dies with the page, a keepalive one is delivered.
function archiveOnLeave(sessionId: string, drop: boolean) {
  try {
    void fetch(archiveSessionPath(sessionId, drop), {
      method: "DELETE",
      headers: { Accept: "application/json" },
      credentials: "same-origin",
      keepalive: true,
    }).catch(() => undefined);
  } catch {
    // Nothing left to tell anyone: the page is gone.
  }
}

// useSessionActions is a row's pin, mark done, rename and archive. Each
// shows at once (a rename once the server took it, without a notice); the notice offers an undo for NOTICE_MS. Pin and mark done are sent
// at once (undo sends the opposite); an archive only hides the row and is
// sent when the time is up, the owner takes another action, the page goes
// or the sidebar unmounts. An archive asks the server first what it would
// lose: anything (or a stopped sandbox that cannot be checked) waits in
// asking for the owner's confirm, which then sends it with drop; a failed
// check is an error notice and archives nothing. One notice at a time:
// an error of a request that ended waits for the notice up to end, it never
// cuts another one's undo short. An error notice stays until dismissed or
// replaced by the owner's next action. tidy is a mark done nobody asked for
// (useAutoDone): it does nothing while an archive's undo or an error shows, and
// its failure is silent, the row is back where it stood.
export function useSessionActions(
  s: Pick<SessionsState, "sessions" | "patch" | "apply" | "hide" | "unhide">,
): {
  pin: (sessionId: string, pinned: boolean) => void;
  settle: (sessionId: string, settled: boolean) => void;
  tidy: (sessionId: string) => void;
  rename: (sessionId: string, title: string) => void;
  archive: (sessionId: string) => void;
  // asking is the archive waiting for the owner's confirm; confirmArchive
  // archives it dropping what it would lose, cancelArchive keeps it.
  asking: ArchiveAsk | null;
  confirmArchive: () => void;
  cancelArchive: () => void;
  notice: Notice | null;
  dismiss: () => void;
  // flush sends the pending archive now and settles when its request ended
  // (true), at once with false when no archive waited.
  flush: () => Promise<boolean>;
} {
  const { sessions, patch, apply, hide, unhide } = s;
  const { t } = useTranslation("sidebar");
  const titleOf = useSessionTitle();
  const [notice, setNotice] = useState<Notice | null>(null);
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  // The archive waiting for its undo window to pass; drop: confirmed; group:
  // every session it takes along that has a row (archiveGroup), id among
  // them.
  const pending = useRef<{ id: string; drop: boolean; group: string[] } | null>(
    null,
  );
  const [asking, setAsking] = useState<ArchiveAsk | null>(null);
  // The archive check on its way (its own object: a later one replaces it).
  const inFlight = useRef<{ sessionId: string } | null>(null);
  // A notice is up; errors that come meanwhile wait in queued. owner is the
  // action whose notice is up: its own failure replaces it at once (its
  // undo would take back nothing).
  const up = useRef(false);
  const owner = useRef<object | null>(null);
  const queued = useRef<string[]>([]);
  // The sentence of the error notice up (null: none): the same error again
  // is not queued behind it.
  const shown = useRef<string | null>(null);
  // Counts the showings: each one gets the next.
  const showings = useRef(0);
  const nextSeq = () => ++showings.current;
  const latest = useRef(sessions);
  useEffect(() => {
    latest.current = sessions;
  });

  const stopTimer = () => {
    if (timer.current !== undefined) clearTimeout(timer.current);
    timer.current = undefined;
  };

  // failed is the sentence that says why a request failed.
  const failed = (err: unknown) => t(errorCode(err), { ns: "errors" });

  // commit sends the pending archive; leaving: the page goes away. Settles
  // when the request ended.
  // A plain archive the server refuses (the agent wrote in the meantime)
  // brings the row back and asks.
  function commit(leaving = false): Promise<void> {
    const p = pending.current;
    if (p === null) return Promise.resolve();
    const { id, drop, group } = p;
    pending.current = null;
    if (leaving) {
      archiveOnLeave(id, drop);
      return Promise.resolve();
    }
    // The server archives the whole group with the one request.
    const removed = () => {
      for (const g of group) apply({ kind: "session.removed", sessionId: g });
    };
    return archiveSession(id, drop).then(removed, (err: unknown) => {
      if (errorCode(err) === "not_found") {
        removed();
        return;
      }
      for (const g of group) unhide(g);
      const check = wouldLose(err);
      if (check !== undefined) {
        setAsking({ sessionId: id, check });
        return;
      }
      report(err);
    });
  }
  // The newest commit, for the page-leave and unmount handlers.
  const commitRef = useRef(commit);
  useEffect(() => {
    commitRef.current = commit;
  });

  // end closes the notice up (its time, its undo, its commit): the first
  // error that waited shows next.
  function end() {
    stopTimer();
    up.current = false;
    owner.current = null;
    shown.current = null;
    const next = queued.current.shift();
    if (next === undefined) setNotice(null);
    else display(failureNotice(next));
  }

  // display shows a notice until the time is up, which commits an archive
  // offered with it. An error notice has no time: it stays until dismissed
  // or replaced, and no archive waits behind it (an action commits before
  // its notice, and whatever ends a notice commits or drops its archive).
  function display(n: Notice, by: object | null = null) {
    stopTimer();
    up.current = true;
    owner.current = by;
    shown.current = n.error ? n.body : null;
    // The same error waiting would show it again after this one.
    if (n.error) queued.current = queued.current.filter((q) => q !== n.body);
    const undo = n.undo;
    const seq = nextSeq();
    setNotice(
      undo
        ? {
            ...n,
            seq,
            undo: () => {
              undo();
              end();
            },
          }
        : { ...n, seq },
    );
    if (n.error) return;
    timer.current = setTimeout(() => {
      timer.current = undefined;
      void commit();
      end();
    }, NOTICE_MS);
  }

  // act offers the notice of a new owner action: the pending archive goes
  // first.
  function act(n: Notice, by: object | null = null) {
    void commit();
    display(n, by);
  }

  // report shows a finished request's failure after the notice up; by is
  // the action that sent it, whose own notice it replaces; lead goes
  // before the reason. Identical
  // errors do not stack: the same sentence as the error up announces that
  // notice again (a new showing), one already waiting is dropped (it shows
  // later).
  function report(err: unknown, by: object | null = null, lead = "") {
    const sentence = lead ? `${lead} ${failed(err)}` : failed(err);
    if (up.current && (by === null || owner.current !== by)) {
      if (sentence === shown.current) {
        const seq = nextSeq();
        setNotice((n) => (n ? { ...n, seq } : n));
      } else if (!queued.current.includes(sentence)) {
        queued.current.push(sentence);
      }
    } else display(failureNotice(sentence));
  }

  // change applies fields at once and sends update; a failure puts the
  // fields back that nothing newer has set (patch). by is the action it is
  // sent for. Returns the fields as they were.
  const change = (
    sessionId: string,
    fields: SessionPatch,
    update: SessionUpdate,
    by: object | null = null,
    quiet = false,
  ): SessionPatch | null => {
    const was = latest.current.find((x) => x.id === sessionId);
    if (!was) return null;
    const before: SessionPatch = {};
    for (const k of Object.keys(fields) as (keyof SessionPatch)[]) {
      (before as Record<string, unknown>)[k] =
        k === "pinned" || k === "settled" ? was[k] === true : was[k];
    }
    const putBack = patch(sessionId, fields, before);
    updateSession(sessionId, update).catch((err: unknown) => {
      putBack();
      if (!quiet) report(err, by);
      else if (owner.current === by) end();
    });
    return before;
  };

  const title = (sessionId: string) => {
    const s = latest.current.find((x) => x.id === sessionId);
    return s ? titleOf(s) : "";
  };

  // flag pins or settles: the server clears the other flag when it sets
  // one (a settled session is not pinned, a pinned one not settled).
  // heading is the notice's title.
  const flag = (
    sessionId: string,
    key: "pinned" | "settled",
    on: boolean,
    heading: string,
    quiet = false,
  ) => {
    void commit();
    const other = key === "pinned" ? "settled" : "pinned";
    const fields: SessionPatch = on
      ? { [key]: true, [other]: false }
      : { [key]: false };
    const by = {};
    const before = change(sessionId, fields, { [key]: on }, by, quiet);
    if (!before) return;
    // Undo sends back every flag the action changed.
    const back: SessionUpdate = {};
    for (const k of [key, other] as const) {
      if (k in fields && before[k] !== fields[k]) back[k] = before[k];
    }
    act(
      {
        title: heading,
        body: title(sessionId),
        icon: key === "pinned" ? "pin" : on ? "check" : "reload",
        undo: () => {
          if (Object.keys(back).length > 0) change(sessionId, back, back);
        },
      },
      by,
    );
  };

  const pin = (sessionId: string, pinned: boolean) =>
    flag(
      sessionId,
      "pinned",
      pinned,
      t(pinned ? "noticePinned" : "noticeUnpinned"),
    );

  const settle = (sessionId: string, settled: boolean) =>
    flag(
      sessionId,
      "settled",
      settled,
      t(settled ? "noticeSettled" : "noticeUnsettled"),
    );

  const tidy = (sessionId: string) => {
    if (pending.current !== null || shown.current !== null) return;
    flag(sessionId, "settled", true, t("noticeSettled"), true);
  };

  // rename sends the title and shows the one the server kept; it leaves a
  // pending archive and its undo alone.
  const rename = (sessionId: string, next: string) => {
    updateSession(sessionId, { title: next }).then(
      (s) =>
        patch(sessionId, {
          title: s.summary.title,
          titlePending: s.summary.titlePending,
        }),
      (err: unknown) => report(err, null, t("renameFailed")),
    );
  };

  // offer hides the row and offers the undo; the archive waits for its time.
  // A build's group goes at once, every row of it (archiveGroup): the notice
  // names the build and counts the rest, the sessions they started too.
  const offer = (sessionId: string, drop: boolean) => {
    const all = latest.current;
    const group = archiveGroup(sessionId, all);
    const s = all.find((x) => x.id === sessionId);
    const head = (s && buildOf(s)) || sessionId;
    const along = all.filter(
      (x) =>
        group.includes(x.id) ||
        (isChild(x) && group.includes(x.parentId ?? "")),
    ).length;
    const body =
      group.length > 1
        ? t("noticeArchivedGroup", {
            title: title(head),
            count: along - 1,
            n: formatNumber(along - 1),
          })
        : title(sessionId);
    for (const g of group) hide(g);
    // act sends the archive pending before this one; this one waits.
    act({
      title: t("noticeArchived"),
      body,
      icon: "archive",
      undo: () => {
        if (pending.current?.id === sessionId) pending.current = null;
        for (const g of group) unhide(g);
      },
    });
    pending.current = { id: sessionId, drop, group };
  };

  // archive asks what would be lost first: nothing, and it goes as before;
  // anything (or a stopped sandbox that cannot be checked) and the owner is
  // asked; a failed check is an error and archives nothing. Only the newest
  // check counts: one superseded by another archive, or cancelled, is
  // ignored when it answers; a second archive of the row being checked is
  // ignored.
  const archive = (sessionId: string) => {
    if (inFlight.current?.sessionId === sessionId) return;
    const mine = { sessionId };
    inFlight.current = mine;
    setAsking(null);
    const done = () => {
      if (inFlight.current !== mine) return false;
      inFlight.current = null;
      return true;
    };
    checkArchive(sessionId).then(
      (check) => {
        if (!done()) return;
        if (needsConfirm(check)) setAsking({ sessionId, check });
        else offer(sessionId, false);
      },
      (err: unknown) => {
        if (done()) report(err);
      },
    );
  };

  const confirmArchive = () => {
    if (asking === null) return;
    setAsking(null);
    offer(asking.sessionId, true);
  };

  // cancelArchive drops the question and a check still on its way.
  const cancelArchive = () => {
    inFlight.current = null;
    setAsking(null);
  };

  const dismiss = () => {
    stopTimer();
    void commit();
    end();
  };

  // flush ends a pending archive's notice as its commit does. Settles true
  // when an archive was sent (its request has ended), false when none
  // waited.
  const flush = (): Promise<boolean> => {
    if (pending.current === null) return Promise.resolve(false);
    stopTimer();
    const sent = commit();
    end();
    return sent.then(() => true);
  };

  // leave sends what waits as the page goes. A page kept for back/forward
  // (persisted) comes back as it was left: the archive is gone by then, so
  // its row and its notice with the Undo go now.
  function leave(e: PageTransitionEvent) {
    const group = pending.current?.group ?? null;
    void commit(true);
    if (!e.persisted || group === null) return;
    for (const g of group) apply({ kind: "session.removed", sessionId: g });
    stopTimer();
    up.current = false;
    owner.current = null;
    queued.current = [];
    shown.current = null;
    setNotice(null);
  }
  const leaveRef = useRef(leave);
  useEffect(() => {
    leaveRef.current = leave;
  });

  // The page goes away: send what waits. Unmounted: the same, in-page.
  useEffect(() => {
    const onLeave = (e: PageTransitionEvent) => leaveRef.current(e);
    window.addEventListener("pagehide", onLeave);
    return () => {
      window.removeEventListener("pagehide", onLeave);
      if (timer.current !== undefined) clearTimeout(timer.current);
      timer.current = undefined;
      void commitRef.current();
    };
  }, []);

  return {
    pin,
    settle,
    tidy,
    rename,
    archive,
    asking,
    confirmArchive,
    cancelArchive,
    notice,
    dismiss,
    flush,
  };
}
