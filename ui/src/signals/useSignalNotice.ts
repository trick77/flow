import { useEffect, useRef, useSyncExternalStore } from "react";
import { useTranslation } from "react-i18next";

import type { ErrorCode, Signal } from "../api/types.gen";
import { formatList, formatNumber } from "../i18n/format";
import { clear, show } from "../notify/store";
import { readStored, STORAGE_KEYS, writeStored } from "../shell/storage";
import { findingLine, leadFinding, useSeparator } from "./parts";

// SLOT is the signals' place in the notice stack.
const SLOT = "signals-new";

// The mark as a store of its own: the browser carries it between visits,
// the page carries it in memory for its life. The browser's copy is read
// once, on the first ask and never again: a mount never resets what the
// page holds. A mark only ever moves forward, whatever tab says it, and
// another tab's dismissal arrives on the storage event.
let current: string | null | undefined = undefined;
const listeners = new Set<() => void>();

// valid is a stored value that is a mark; anything else is no mark.
function valid(raw: string | null): string | null {
  return raw !== null && Number.isFinite(Date.parse(raw)) ? raw : null;
}

function readMark(): string | null {
  return valid(readStored(STORAGE_KEYS.signalsSeen));
}

// later is the later of two marks.
function later(a: string | null, b: string | null): string | null {
  if (a === null) return b;
  if (b === null) return a;
  return Date.parse(b) > Date.parse(a) ? b : a;
}

function snapshotMark(): string | null {
  if (current === undefined) current = readMark();
  return current;
}

// onStorage takes another tab's mark in: its dismissal marks this tab's
// signals seen too.
function onStorage(e: StorageEvent): void {
  if (e.key !== STORAGE_KEYS.signalsSeen) return;
  const now = snapshotMark();
  const moved = later(now, valid(e.newValue));
  if (moved === null || moved === now) return;
  current = moved;
  for (const l of listeners) l();
}

function subscribeMark(l: () => void): () => void {
  window.addEventListener("storage", onStorage);
  listeners.add(l);
  return () => {
    listeners.delete(l);
    window.removeEventListener("storage", onStorage);
  };
}

function storeMark(at: string): void {
  // Only forward: re-read the store before writing, so a tab left behind
  // (or racing a dismissal in another) never writes a step back.
  const stored = readMark();
  const top = later(stored, at);
  if (top !== null && top !== stored)
    writeStored(STORAGE_KEYS.signalsSeen, top);
  const now = snapshotMark();
  const moved = later(now, top);
  if (moved === null || moved === now) return;
  current = moved;
  for (const l of listeners) l();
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
// own, and no action while the signals view shows (it is open already). A
// list that failed to load raises nothing new and stores nothing: what an
// earlier look showed stands until the owner dismisses it.
export function useSignalNotice(
  signals: Signal[],
  loaded: boolean,
  error: ErrorCode | null,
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
    // A list that failed to load raises nothing new and stores nothing;
    // what an earlier look showed stands, and dismissing it still works.
    if (!loaded || error !== null) return;
    if (mark === null) {
      // The backlog is not announced: the mark starts at what there is —
      // the epoch over an empty first load, so the first signal ever is
      // news. Never the browser's clock: createdAt is the server's.
      storeMark(newestAt !== "" ? newestAt : new Date(0).toISOString());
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
  }, [
    loaded,
    error,
    mark,
    newsIds,
    newestAt,
    openId,
    title,
    body,
    onSignals,
    t,
  ]);

  useEffect(() => () => clear(SLOT), []);
}
