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

// usePresence tells the server while this tab is in front (visible and
// focused), at once and then every intervalMs: no push goes out then. When it
// stops being in front it says so once, as a keepalive request that outlives
// a closing tab. Nothing is sent while it is not in front; failures are
// ignored.
export function usePresence(intervalMs = PRESENCE_MS): void {
  const [tab] = useState(tabId);
  useEffect(() => {
    let timer: ReturnType<typeof setInterval> | null = null;
    const send = (active: boolean) => {
      postPresence({ tab, active }, !active).catch(() => undefined);
    };
    const start = () => {
      if (timer !== null) return;
      send(true);
      timer = setInterval(() => send(true), intervalMs);
    };
    const stop = () => {
      if (timer === null) return;
      clearInterval(timer);
      timer = null;
      send(false);
    };
    const update = () => (pageActive() ? start() : stop());
    update();
    window.addEventListener("focus", update);
    window.addEventListener("blur", update);
    window.addEventListener("pageshow", update);
    window.addEventListener("pagehide", stop);
    document.addEventListener("visibilitychange", update);
    return () => {
      window.removeEventListener("focus", update);
      window.removeEventListener("blur", update);
      window.removeEventListener("pageshow", update);
      window.removeEventListener("pagehide", stop);
      document.removeEventListener("visibilitychange", update);
      stop();
    };
  }, [tab, intervalMs]);
}
