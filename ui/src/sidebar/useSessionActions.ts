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
// sent when the time is up, another action is offered, the page goes or
// the sidebar unmounts. One notice at a time.
export function useSessionActions(
  s: Pick<SessionsState, "sessions" | "patch" | "apply" | "hide" | "unhide">,
): {
  pin: (sessionId: string, pinned: boolean) => void;
  settle: (sessionId: string, settled: boolean) => void;
  archive: (sessionId: string) => void;
  notice: Notice | null;
  dismiss: () => void;
} {
  const { sessions, patch, apply, hide, unhide } = s;
  const { t } = useTranslation("sidebar");
  const [notice, setNotice] = useState<Notice | null>(null);
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  // The archive waiting for its undo window to pass.
  const pending = useRef<string | null>(null);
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

  // commit sends the pending archive; leaving: the page goes away.
  function commit(leaving = false) {
    const id = pending.current;
    if (id === null) return;
    pending.current = null;
    if (leaving) {
      archiveOnLeave(id);
      return;
    }
    archiveSession(id).then(
      () => apply({ kind: "session.removed", sessionId: id }),
      (err: unknown) => {
        if (errorCode(err) === "not_found") {
          apply({ kind: "session.removed", sessionId: id });
          return;
        }
        unhide(id);
        show({ text: failed(err), error: true });
      },
    );
  }
  // The newest commit, for the page-leave and unmount handlers.
  const commitRef = useRef(commit);
  useEffect(() => {
    commitRef.current = commit;
  });

  // show offers a notice: the pending archive goes first, then the notice
  // shows until the time is up (which commits an archive offered with it).
  function show(n: Notice) {
    commit();
    stopTimer();
    const undo = n.undo;
    setNotice(
      undo
        ? {
            ...n,
            undo: () => {
              stopTimer();
              setNotice(null);
              undo();
            },
          }
        : n,
    );
    timer.current = setTimeout(() => {
      timer.current = undefined;
      commit();
      setNotice(null);
    }, NOTICE_MS);
  }

  // change applies fields at once and sends update; a failure puts the
  // fields back. Returns the fields as they were.
  const change = (
    sessionId: string,
    fields: SessionPatch,
    update: SessionUpdate,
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
      show({ text: failed(err), error: true });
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
    commit();
    const other = key === "pinned" ? "settled" : "pinned";
    const fields: SessionPatch = on
      ? { [key]: true, [other]: false }
      : { [key]: false };
    const before = change(sessionId, fields, { [key]: on });
    if (!before) return;
    // Undo sends back every flag the action changed.
    const back: SessionUpdate = {};
    for (const k of [key, other] as const) {
      if (k in fields && before[k] !== fields[k]) back[k] = before[k];
    }
    show({
      text,
      undo: () => {
        if (Object.keys(back).length > 0) change(sessionId, back, back);
      },
    });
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
    // show sends the archive pending before this one; this one waits.
    show({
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
    commit();
    setNotice(null);
  };

  // The page goes away: send what waits. Unmounted: the same, in-page.
  useEffect(() => {
    const onLeave = () => commitRef.current(true);
    window.addEventListener("pagehide", onLeave);
    return () => {
      window.removeEventListener("pagehide", onLeave);
      if (timer.current !== undefined) clearTimeout(timer.current);
      timer.current = undefined;
      commitRef.current();
    };
  }, []);

  return { pin, settle, archive, notice, dismiss };
}
