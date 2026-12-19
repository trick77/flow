import { useEffect, useRef, useSyncExternalStore } from "react";
import { useTranslation } from "react-i18next";

import type { Signal } from "../api/types.gen";
import { formatList, formatNumber } from "../i18n/format";
import { clear, show } from "../notify/store";
import { readStored, STORAGE_KEYS, writeStored } from "../shell/storage";
import { findingLine, leadFinding, useSeparator } from "./parts";

// SLOT is the signals' place in the notice stack.
const SLOT = "signals-new";

// The mark as a store of its own: the browser carries it between visits,
// the page carries it in memory for its life. A store that is missing,
// blocked or full is never a problem: it reads as no mark, and what the
// page stores stays in the page. Each mount reads it again.
let current: string | null = null;
const listeners = new Set<() => void>();

function readMark(): string | null {
  const raw = readStored(STORAGE_KEYS.signalsSeen);
  return raw !== null && Number.isFinite(Date.parse(raw)) ? raw : null;
}

function subscribeMark(l: () => void): () => void {
  current = readMark();
  listeners.add(l);
  return () => {
    listeners.delete(l);
  };
}

function storeMark(at: string): void {
  current = at;
  writeStored(STORAGE_KEYS.signalsSeen, at);
  for (const l of listeners) l();
}

function snapshotMark(): string | null {
  return current;
}

// useSignalNotice holds the sticky "New signal" while the list holds
// signals the owner has not been told of: those after the mark
// (flow.signals.seen), which reaches back over signals that arrived while
// the app was closed or the stream was down. The first load stores what
// there is and says nothing: the backlog is not announced. One signal says
// its repository and its lead finding (or why no session was started),
// several say their repositories and open the list. Dismissing it, or
// opening what it names, marks everything it showed seen and takes it
// down; a signal later than the mark brings it back. It has no time of its
// own, and no action while the signals view shows (it is open already).
export function useSignalNotice(
  signals: Signal[],
  loaded: boolean,
  open: (id?: string) => void,
  onSignals: boolean,
): void {
  const { t } = useTranslation("signals");
  const sep = useSeparator();
  const mark = useSyncExternalStore(subscribeMark, snapshotMark, snapshotMark);

  // The actions reach the latest open: the effect below runs on the new
  // signals' ids, not on every render.
  const latest = useRef({ open });
  useEffect(() => {
    latest.current = { open };
  });

  // The signals the owner has not been told of, oldest arrival first, and
  // the words the notice says, worked out here so the effect runs only when
  // they change.
  const news = signals
    .filter((s) => mark === null || Date.parse(s.createdAt) > Date.parse(mark))
    .sort((a, b) => Date.parse(a.createdAt) - Date.parse(b.createdAt));
  const newsIds = news.map((s) => s.id).join("\n");
  const newestAt = news.length === 0 ? "" : news[news.length - 1].createdAt;
  const one = news.length === 1 ? news[0] : undefined;
  const openId = one?.id;
  const lead = one === undefined ? undefined : leadFinding(one.findings);
  const oneBody =
    one === undefined
      ? ""
      : one.status === "unmatched"
        ? t("unmatchedNote", { repo: one.repo })
        : lead === undefined
          ? one.repo
          : `${one.repo}${sep}${findingLine(lead)}`;
  const repos = [...new Set(news.map((s) => s.repo))];
  const named = repos.slice(0, 3);
  const manyBody =
    repos.length > named.length
      ? `${formatList(named)}${sep}${t("more", {
          n: formatNumber(repos.length - named.length),
        })}`
      : formatList(named);
  const body = one === undefined ? manyBody : oneBody;
  const title =
    one === undefined
      ? t("noticeMany", { count: news.length, n: formatNumber(news.length) })
      : t("noticeOne");

  // The showing's own seq: a signal that was added is news (enters anew,
  // announced again); one that went, or a new body, replaces it in place.
  const seq = useRef(0);
  const shownIds = useRef<string[]>([]);

  useEffect(() => {
    if (!loaded) return;
    if (mark === null) {
      // The backlog is not announced: the mark starts at what there is.
      storeMark(newestAt !== "" ? newestAt : new Date().toISOString());
      shownIds.current = [];
      clear(SLOT);
      return;
    }
    const ids = newsIds === "" ? [] : newsIds.split("\n");
    if (ids.length === 0) {
      shownIds.current = [];
      clear(SLOT);
      return;
    }
    if (ids.some((id) => !shownIds.current.includes(id))) seq.current += 1;
    shownIds.current = ids;
    // Dismissing, or opening what it names, marks everything it showed
    // seen and takes the slot down.
    const ack = () => {
      storeMark(newestAt);
      shownIds.current = [];
      clear(SLOT);
    };
    show(
      SLOT,
      {
        title,
        body,
        icon: "shield",
        seq: seq.current,
        actions: onSignals
          ? undefined
          : [
              {
                label: t("noticeOpen"),
                run: () => {
                  ack();
                  if (openId === undefined) latest.current.open();
                  else latest.current.open(openId);
                },
              },
            ],
      },
      { ms: null, onDismiss: ack },
    );
  }, [loaded, mark, newsIds, newestAt, openId, title, body, onSignals, t]);

  useEffect(() => () => clear(SLOT), []);
}
