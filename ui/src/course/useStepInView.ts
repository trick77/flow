import { useEffect, useRef, useState, type RefObject } from "react";

import { atBottom } from "../timeline/Timeline";

// useStepInView is the step key (stepKey) of the section in view in the
// stream: the last step marker (StepMarker's data-step, the current cycle's
// only) whose top lies above the middle of the stream's view; at the
// scroller's end (as the stream's own bottom test reads it) the last marker;
// above the first marker none. Only while the column is shown: hidden, it
// reads no layout and is undefined. dep changes with the slip: a new reading
// then.
export function useStepInView(
  stage: RefObject<HTMLElement | null>,
  col: RefObject<HTMLElement | null>,
  dep: unknown,
): string | undefined {
  const [key, setKey] = useState<string>();
  const last = useRef<string | undefined>(undefined);
  const schedule = useRef<(() => void) | undefined>(undefined);

  useEffect(() => {
    const st = stage.current;
    if (!st) return;
    let frame = 0;
    // The stream's content: markers move with its size (a section folded,
    // new entries) without a scroll. Found anew on every reading: the
    // stream may come after the stage.
    let content: Element | null = null;
    const ro =
      typeof ResizeObserver === "undefined"
        ? undefined
        : new ResizeObserver(() => queue());
    ro?.observe(st);
    const watch = () => {
      const tl = st.querySelector(".tl");
      if (tl === content) return;
      if (content) ro?.unobserve(content);
      content = tl;
      if (tl) ro?.observe(tl);
    };
    const set = (k: string | undefined) => {
      if (k === last.current) return;
      last.current = k;
      setKey(k);
    };
    const measure = () => {
      frame = 0;
      watch();
      const c = col.current;
      if (!c || getComputedStyle(c).display === "none") {
        set(undefined);
        return;
      }
      const marks = st.querySelectorAll<HTMLElement>(".mk[data-step]");
      if (marks.length === 0) {
        set(undefined);
        return;
      }
      const end = marks[marks.length - 1];
      const sc = end.closest<HTMLElement>(".timeline");
      if (sc && atBottom(sc)) {
        set(end.dataset.step);
        return;
      }
      // The line: the middle of the stream's view, where a row's click
      // (openMarker) centres the marker.
      const box = sc ?? st;
      const line = box.getBoundingClientRect().top + 0.5 * box.clientHeight;
      let found: string | undefined;
      for (const m of marks) {
        if (m.getBoundingClientRect().top >= line) break;
        found = m.dataset.step;
      }
      set(found);
    };
    // One reading per frame, however many events come in it.
    const queue = () => {
      if (frame === 0) frame = requestAnimationFrame(measure);
    };
    schedule.current = queue;
    // Scroll does not bubble: caught on its way down to the scroller.
    st.addEventListener("scroll", queue, true);
    window.addEventListener("resize", queue);
    queue();
    return () => {
      schedule.current = undefined;
      st.removeEventListener("scroll", queue, true);
      window.removeEventListener("resize", queue);
      ro?.disconnect();
      if (frame !== 0) cancelAnimationFrame(frame);
    };
  }, [stage, col]);

  useEffect(() => {
    schedule.current?.();
  }, [dep]);

  return key;
}
