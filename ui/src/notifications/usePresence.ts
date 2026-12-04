import { useEffect, useState } from "react";

import { postPresence } from "../api";
import { pageActive } from "../shell/useMarkSeen";

// The tab id's alphabet: the 64 characters the server takes.
const ALPHABET =
  "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_-";

// tabId is a random id for this page load, 16 characters.
export function tabId(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(16));
  return Array.from(bytes, (b) => ALPHABET[b & 63]).join("");
}

export const PRESENCE_MS = 20_000;
// IDLE_MS: without input for this long the owner is taken to be away, even
// with the tab in front (a computer left alone would silence every push on
// every device).
export const IDLE_MS = 5 * 60_000;

// The input that says the owner is at this tab.
const INPUT = [
  "pointerdown",
  "pointermove",
  "keydown",
  "wheel",
  "touchstart",
] as const;

// usePresence tells the server while this tab is in front (visible and
// focused) and the owner is using it (input in the last idleMs), at once and
// then every intervalMs: no push goes out then. When that ends it says so
// once, as a keepalive request that outlives a closing tab; the next input
// in front starts it again. Nothing is sent otherwise; failures are ignored.
// An input only notes its time: no request, no render.
export function usePresence(intervalMs = PRESENCE_MS, idleMs = IDLE_MS): void {
  const [tab] = useState(tabId);
  useEffect(() => {
    // Opening the page counts as input.
    let lastInput = Date.now();
    let timer: ReturnType<typeof setInterval> | null = null;
    let idle: ReturnType<typeof setTimeout> | null = null;
    // Posts go one after the other: a false and a true sent at once could
    // reach the server swapped and make it forget a tab in front. What waits
    // collapses to the latest state. A page going away cannot wait: its
    // last post goes at once.
    let busy = false;
    let waiting: boolean | null = null;
    const post = (active: boolean) =>
      postPresence({ tab, active }, !active).catch(() => undefined);
    const flush = () => {
      if (busy || waiting === null) return;
      const active = waiting;
      waiting = null;
      busy = true;
      void post(active).then(() => {
        busy = false;
        flush();
      });
    };
    const send = (active: boolean) => {
      waiting = active;
      flush();
    };
    // watchIdle wakes up when the last input is idleMs old: away then, or
    // asleep again for what is left.
    const watchIdle = () => {
      idle = setTimeout(
        () => {
          idle = null;
          if (Date.now() - lastInput >= idleMs) stop();
          else watchIdle();
        },
        lastInput + idleMs - Date.now(),
      );
    };
    const start = () => {
      if (timer !== null) return;
      send(true);
      timer = setInterval(() => send(true), intervalMs);
      watchIdle();
    };
    const stop = (now = false) => {
      if (timer === null) return;
      clearInterval(timer);
      timer = null;
      if (idle !== null) clearTimeout(idle);
      idle = null;
      if (!now) {
        send(false);
        return;
      }
      waiting = null;
      void post(false);
    };
    const leave = () => stop(true);
    const update = () =>
      pageActive() && Date.now() - lastInput < idleMs ? start() : stop();
    const onInput = () => {
      lastInput = Date.now();
      if (timer === null) update();
    };
    update();
    window.addEventListener("focus", update);
    window.addEventListener("blur", update);
    window.addEventListener("pageshow", update);
    window.addEventListener("pagehide", leave);
    document.addEventListener("visibilitychange", update);
    for (const e of INPUT) {
      window.addEventListener(e, onInput, { passive: true });
    }
    return () => {
      window.removeEventListener("focus", update);
      window.removeEventListener("blur", update);
      window.removeEventListener("pageshow", update);
      window.removeEventListener("pagehide", leave);
      document.removeEventListener("visibilitychange", update);
      for (const e of INPUT) window.removeEventListener(e, onInput);
      stop();
    };
  }, [tab, intervalMs, idleMs]);
}
