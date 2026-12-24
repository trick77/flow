import { useSyncExternalStore } from "react";

import type { IconName } from "../shell/Icon";

// The app's notices, bottom right: any part of the UI puts one up. A slot
// (id) holds one notice; showing into a taken slot replaces it in place
// while it is the same showing (seq), so a channel with its own queue (a
// row's actions) keeps one place in the stack; a new showing moves to the
// end. Timers live here, not in a component: a notice ends on time with
// the stack unmounted too.

// NoticeAction is an extra button on a notice, styled like Undo.
export interface NoticeAction {
  label: string;
  run: () => void;
}

// Notice is one toast: its title says what was done (or that it failed),
// body the detail (empty: no second line), icon in the tile; an undo while
// it can be taken back. An error stays until dismissed unless told
// otherwise.
export interface Notice {
  title: string;
  body: string;
  icon: IconName;
  error?: boolean;
  undo?: () => void;
  actions?: NoticeAction[];
  // Which showing this is: a new one re-enters (animation, re-announce).
  seq?: number;
}

// How long a notice shows, and how long an archive waits for an undo. An
// error notice has no time: it stays until dismissed.
export const NOTICE_MS = 5000;

export interface NoticeView {
  id: string;
  notice: Notice;
  dismiss: () => void;
}

interface Entry {
  id: string;
  notice: Notice;
  ms: number | null;
  onDismiss?: () => void;
  timer?: ReturnType<typeof setTimeout>;
  // Put up by notify: another notify of the same sentence re-announces it.
  oneOff: boolean;
  view: NoticeView;
}

let entries: Entry[] = [];
let views: NoticeView[] = [];
let counter = 0;
const listeners = new Set<() => void>();

function emit() {
  views = entries.map((e) => e.view);
  for (const l of listeners) l();
}

function arm(e: Entry) {
  if (e.timer !== undefined) clearTimeout(e.timer);
  e.timer = undefined;
  if (e.ms === null) return;
  const id = e.id;
  // An entry replaced in place without a new showing carries the handle
  // over: the slot's current entry decides, not the one that armed it.
  const handle = setTimeout(() => {
    const now = entries.find((x) => x.id === id);
    if (now === undefined || now.timer !== handle) return;
    now.timer = undefined;
    clear(id);
  }, e.ms);
  e.timer = handle;
}

function put(
  id: string,
  n: Notice,
  opts: { ms?: number | null; onDismiss?: () => void } | undefined,
  oneOff: boolean,
) {
  const ms =
    opts?.ms === undefined ? (n.error === true ? null : NOTICE_MS) : opts.ms;
  const at = entries.findIndex((e) => e.id === id);
  const old = at === -1 ? undefined : entries[at];
  const entry: Entry = {
    id,
    notice: n,
    ms,
    onDismiss: opts?.onDismiss,
    timer: old?.timer,
    oneOff,
    view: {
      id,
      notice: n,
      dismiss: () => {
        const now = entries.find((x) => x.id === id);
        if (now === undefined) return;
        if (now.onDismiss) now.onDismiss();
        else clear(id);
      },
    },
  };
  if (old === undefined) {
    entries = [...entries, entry];
    arm(entry);
  } else {
    const again = (old.notice.seq ?? 0) !== (n.seq ?? 0);
    // A new showing is news: it goes to the end of the stack (newest),
    // where it shows even with older ones waiting. The same showing stays
    // in place.
    entries = again
      ? [...entries.filter((e) => e !== old), entry]
      : entries.map((e) => (e === old ? entry : e));
    // A new showing or another time starts the clock again.
    if (again || old.ms !== ms) arm(entry);
  }
  emit();
}

// show puts n in the slot id, replacing what was there in place. ms:
// undefined → NOTICE_MS for a non-error, none for an error; null → stays
// until cleared or dismissed. onDismiss runs when the owner closes it
// (a click on it, Escape); without one the slot is cleared.
export function show(
  id: string,
  n: Notice,
  opts?: { ms?: number | null; onDismiss?: () => void },
): void {
  put(id, n, opts, false);
}

// clear takes the slot id down; an empty slot is left alone.
export function clear(id: string): void {
  const e = entries.find((x) => x.id === id);
  if (e === undefined) return;
  if (e.timer !== undefined) clearTimeout(e.timer);
  e.timer = undefined;
  entries = entries.filter((x) => x !== e);
  emit();
}

// notify puts up a one-off notice in a fresh slot and returns its id. The
// same sentence (title and body) as one already up re-announces that one
// (new seq, its timer restarts) instead of stacking a second.
export function notify(n: Notice, opts?: { ms?: number | null }): string {
  const same = entries.find(
    (e) => e.oneOff && e.notice.title === n.title && e.notice.body === n.body,
  );
  if (same !== undefined) {
    put(same.id, { ...n, seq: (same.notice.seq ?? 0) + 1 }, opts, true);
    return same.id;
  }
  counter += 1;
  const id = `notify-${counter}`;
  put(id, { ...n, seq: n.seq ?? 0 }, opts, true);
  return id;
}

function subscribe(l: () => void) {
  listeners.add(l);
  return () => {
    listeners.delete(l);
  };
}

const snapshot = () => views;

// useNotices is the stack, oldest first.
export function useNotices(): NoticeView[] {
  return useSyncExternalStore(subscribe, snapshot, snapshot);
}

// resetNotices empties the store, timers included (tests).
export function resetNotices(): void {
  for (const e of entries) if (e.timer !== undefined) clearTimeout(e.timer);
  entries = [];
  counter = 0;
  emit();
}
