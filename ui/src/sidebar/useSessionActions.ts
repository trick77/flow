import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { archiveSession, errorCode, updateSession } from "../api";
import type { SessionUpdate } from "../api/types.gen";
import type { SessionPatch, SessionsState } from "./useSessions";

// Notice is the line at the sidebar's foot after a row's action: what was
// done, an undo while it can be taken back, or an error.
export interface Notice {
  text: string;
  undo?: () => void;
  error?: boolean;
}

// How long a notice shows, and how long an archive waits for an undo.
export const NOTICE_MS = 5000;

// archiveOnLeave sends a pending archive as the page goes away: a plain
// request dies with the page, a keepalive one is delivered.
function archiveOnLeave(sessionId: string) {
  try {
    void fetch(`/api/sessions/${encodeURIComponent(sessionId)}`, {
      method: "DELETE",
      headers: { Accept: "application/json" },
      credentials: "same-origin",
      keepalive: true,
    }).catch(() => undefined);
  } catch {
    // Nothing left to tell anyone: the page is gone.
  }
}

// useSessionActions is a row's pin, mark done and archive. Each shows at
// once; the notice offers an undo for NOTICE_MS. Pin and mark done are sent
// at once (undo sends the opposite); an archive only hides the row and is
// sent when the time is up, the owner takes another action, the page goes
// or the sidebar unmounts. One notice at a time: an error of a request that
// ended waits for the notice up to end, it never cuts another one's undo
// short.
export function useSessionActions(
  s: Pick<SessionsState, "sessions" | "patch" | "apply" | "hide" | "unhide">,
): {
  pin: (sessionId: string, pinned: boolean) => void;
  settle: (sessionId: string, settled: boolean) => void;
  archive: (sessionId: string) => void;
  notice: Notice | null;
  dismiss: () => void;
  // flush sends the pending archive now and settles when its request ended
  // (true), at once with false when no archive waited.
  flush: () => Promise<boolean>;
} {
  const { sessions, patch, apply, hide, unhide } = s;
  const { t } = useTranslation("sidebar");
  const [notice, setNotice] = useState<Notice | null>(null);
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  // The archive waiting for its undo window to pass.
  const pending = useRef<string | null>(null);
  // A notice is up; errors that come meanwhile wait in queued. owner is the
  // action whose notice is up: its own failure replaces it at once (its
  // undo would take back nothing).
  const up = useRef(false);
  const owner = useRef<object | null>(null);
  const queued = useRef<string[]>([]);
  const latest = useRef(sessions);
  useEffect(() => {
    latest.current = sessions;
  });

  const stopTimer = () => {
    if (timer.current !== undefined) clearTimeout(timer.current);
    timer.current = undefined;
  };

  const failed = (err: unknown) =>
    t("actionFailed", { error: t(errorCode(err), { ns: "errors" }) });

  // commit sends the pending archive; leaving: the page goes away. Settles
  // when the request ended.
  function commit(leaving = false): Promise<void> {
    const id = pending.current;
    if (id === null) return Promise.resolve();
    pending.current = null;
    if (leaving) {
      archiveOnLeave(id);
      return Promise.resolve();
    }
    return archiveSession(id).then(
      () => apply({ kind: "session.removed", sessionId: id }),
      (err: unknown) => {
        if (errorCode(err) === "not_found") {
          apply({ kind: "session.removed", sessionId: id });
          return;
        }
        unhide(id);
        report(err);
      },
    );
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
    const next = queued.current.shift();
    if (next === undefined) setNotice(null);
    else display({ text: next, error: true });
  }

  // display shows a notice until the time is up, which commits an archive
  // offered with it.
  function display(n: Notice, by: object | null = null) {
    stopTimer();
    up.current = true;
    owner.current = by;
    const undo = n.undo;
    setNotice(
      undo
        ? {
            ...n,
            undo: () => {
              undo();
              end();
            },
          }
        : n,
    );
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
  // the action that sent it, whose own notice it replaces.
  function report(err: unknown, by: object | null = null) {
    const text = failed(err);
    if (up.current && (by === null || owner.current !== by)) {
      queued.current.push(text);
    } else display({ text, error: true });
  }

  // change applies fields at once and sends update; a failure puts the
  // fields back. by is the action it is sent for. Returns the fields as
  // they were.
  const change = (
    sessionId: string,
    fields: SessionPatch,
    update: SessionUpdate,
    by: object | null = null,
  ): SessionPatch | null => {
    const was = latest.current.find((x) => x.id === sessionId);
    if (!was) return null;
    const before: SessionPatch = {};
    for (const k of Object.keys(fields) as (keyof SessionPatch)[]) {
      (before as Record<string, unknown>)[k] =
        k === "pinned" || k === "settled" ? was[k] === true : was[k];
    }
    patch(sessionId, fields);
    updateSession(sessionId, update).catch((err: unknown) => {
      patch(sessionId, before);
      report(err, by);
    });
    return before;
  };

  // flag pins or settles: the server clears the other flag when it sets
  // one (a settled session is not pinned, a pinned one not settled).
  const flag = (
    sessionId: string,
    key: "pinned" | "settled",
    on: boolean,
    text: string,
  ) => {
    void commit();
    const other = key === "pinned" ? "settled" : "pinned";
    const fields: SessionPatch = on
      ? { [key]: true, [other]: false }
      : { [key]: false };
    const by = {};
    const before = change(sessionId, fields, { [key]: on }, by);
    if (!before) return;
    // Undo sends back every flag the action changed.
    const back: SessionUpdate = {};
    for (const k of [key, other] as const) {
      if (k in fields && before[k] !== fields[k]) back[k] = before[k];
    }
    act(
      {
        text,
        undo: () => {
          if (Object.keys(back).length > 0) change(sessionId, back, back);
        },
      },
      by,
    );
  };

  const title = (sessionId: string) =>
    latest.current.find((x) => x.id === sessionId)?.title ?? "";

  const pin = (sessionId: string, pinned: boolean) =>
    flag(
      sessionId,
      "pinned",
      pinned,
      t(pinned ? "noticePinned" : "noticeUnpinned", {
        title: title(sessionId),
      }),
    );

  const settle = (sessionId: string, settled: boolean) =>
    flag(
      sessionId,
      "settled",
      settled,
      t(settled ? "noticeSettled" : "noticeUnsettled", {
        title: title(sessionId),
      }),
    );

  const archive = (sessionId: string) => {
    const text = t("noticeArchived", { title: title(sessionId) });
    hide(sessionId);
    // act sends the archive pending before this one; this one waits.
    act({
      text,
      undo: () => {
        if (pending.current === sessionId) pending.current = null;
        unhide(sessionId);
      },
    });
    pending.current = sessionId;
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
    const id = pending.current;
    void commit(true);
    if (!e.persisted || id === null) return;
    apply({ kind: "session.removed", sessionId: id });
    stopTimer();
    up.current = false;
    owner.current = null;
    queued.current = [];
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

  return { pin, settle, archive, notice, dismiss, flush };
}
