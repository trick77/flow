import {
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  type RefObject,
} from "react";

import { isComposingKey } from "../shell/composingKey";
import { onScreen } from "../shell/useEscapeClose";
import { POPUP, UNSEEN } from "./useShiftTabToggle";

// What an Escape closes before it stops a turn: a popup, a floating panel
// without a popup's role, a hover card and an error notice (their handlers
// let the key go on).
const FIRST = `${POPUP}, .pop, .way-pop, .recap-pop:not(.inline), .recap-card, .sb-toast.is-error`;

// Escape is these fields' own (a rename, a search, vim in the terminal).
const FIELD =
  'input, textarea, select, [contenteditable]:not([contenteditable="false"])';

// useEscapeStop lets Escape stop the running turn, as in the Claude Code CLI:
// from the composer (root), a button or nothing focused, not from another
// field. Only while root's view is on screen, and only when the key has
// nothing else to close or leave; a held key does nothing. Without stop there
// is nothing to stop.
export function useEscapeStop(
  root: RefObject<HTMLElement | null>,
  stop: (() => void) | undefined,
) {
  const latest = useRef(stop);
  useLayoutEffect(() => {
    latest.current = stop;
  });
  useEffect(() => {
    // Looked up before any handler runs: what this press closes may be gone
    // from the page by the time it gets back up to the window.
    let taken = false;
    const onCapture = (e: KeyboardEvent) => {
      if (e.key === "Escape")
        taken = [...document.querySelectorAll(FIRST)].some(onScreen);
    };
    const onKey = (e: KeyboardEvent) => {
      if (
        e.key !== "Escape" ||
        e.shiftKey ||
        e.ctrlKey ||
        e.altKey ||
        e.metaKey ||
        e.repeat ||
        e.defaultPrevented ||
        isComposingKey(e) ||
        taken
      )
        return;
      const at = e.target;
      if (
        at instanceof Element &&
        at.closest(FIELD) &&
        !root.current?.contains(at)
      )
        return;
      const view = root.current?.closest<HTMLElement>(".view");
      if (!view || view.closest(UNSEEN)) return;
      if (!latest.current) return;
      e.preventDefault();
      latest.current();
    };
    window.addEventListener("keydown", onCapture, true);
    window.addEventListener("keydown", onKey);
    return () => {
      window.removeEventListener("keydown", onCapture, true);
      window.removeEventListener("keydown", onKey);
    };
  }, [root]);
}

// useStoppedTurn remembers that the open turn was told to stop. It goes on
// until its end arrives, and a queued message's turn may follow at once: a
// second Escape meant for the first would stop that one. turn tells the turns
// apart (its start). mark(false) takes a failed stop back.
export function useStoppedTurn(
  running: boolean,
  turn = "",
): [stopped: boolean, mark: (on: boolean) => void] {
  const [stopped, setStopped] = useState<string | null>(null);
  if (stopped !== null && (!running || stopped !== turn)) setStopped(null);
  return [running && stopped === turn, (on) => setStopped(on ? turn : null)];
}
