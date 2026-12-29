import { useEffect, useRef, useState } from "react";

// Characters per ms (600 a second): above what a model streams steadily, so
// only a lump is held back.
const BASE_RATE = 0.6;
// A backlog the base rate would not clear in this long is shown faster: the
// text must not trail what has arrived.
const CATCH_UP_MS = 300;
// Two frames at 60 Hz: each step parses the block again, and steps closer
// together look no smoother.
const STEP_MS = 33;
// Longer blocks are not paced: each step parses the whole block as Markdown
// again, and its measured cost grows with the length.
const PACE_MAX_CHARS = 3000;

// atOnce: motion is not wanted, or no frame would come to show the rest.
const atOnce = () =>
  document.hidden ||
  (typeof window.matchMedia === "function" &&
    window.matchMedia("(prefers-reduced-motion: reduce)").matches);

// whole moves a cut out of the middle of a surrogate pair.
const whole = (text: string, end: number) =>
  /^[\uD800-\uDBFF][\uDC00-\uDFFF]/.test(text.slice(end - 1, end + 1))
    ? end + 1
    : end;

// usePacedText: the part of a live block's text to show, so that a lump
// appears at an even rate. What is there at mount shows whole.
export function usePacedText(text: string, live: boolean | undefined): string {
  const [shown, setShown] = useState(text);
  const pace = useRef({
    text,
    idle: true,
    rate: BASE_RATE,
    // The last step's time.
    last: -Infinity,
    // Characters due by the time since, which the current rate counts from.
    due: 0,
    since: 0,
  });

  let visible = shown;
  if (
    shown !== text &&
    (!live ||
      text.length > PACE_MAX_CHARS ||
      !text.startsWith(shown) ||
      atOnce())
  ) {
    // Set during render, not in an effect: nothing trails after the end.
    visible = text;
    setShown(text);
  }

  useEffect(() => {
    const p = pace.current;
    if (visible === text) {
      p.idle = true;
      return;
    }
    const dueAt = (now: number) => p.due + Math.max(0, now - p.since) * p.rate;
    if (p.idle || p.text !== text) {
      const now = performance.now();
      // Never slower while a backlog is open: each delta would start the
      // catch-up time again.
      const rate = Math.max(
        p.idle ? BASE_RATE : p.rate,
        (text.length - visible.length) / CATCH_UP_MS,
      );
      // The time up to here counts at the old rate: at a lump's it would show
      // most of the lump at once. Without a backlog it does not count, and the
      // first frame shows one step, however late it comes.
      p.due = p.idle ? STEP_MS * rate : dueAt(now);
      p.since = p.idle ? Infinity : now;
      p.rate = rate;
      p.text = text;
      p.idle = false;
    }
    const step = (ts: number) => {
      if (ts - p.last < STEP_MS) {
        frame = requestAnimationFrame(step);
        return;
      }
      const end = visible.length + Math.ceil(dueAt(ts));
      p.last = p.since = ts;
      p.due = 0;
      // A rest smaller than a step goes along: not worth a parse of its own.
      const rest = text.length - end;
      setShown(
        rest < STEP_MS * p.rate ? text : text.slice(0, whole(text, end)),
      );
    };
    let frame = requestAnimationFrame(step);
    // A hidden tab gets no frames.
    const onVisibility = () => {
      if (document.hidden) setShown(text);
    };
    document.addEventListener("visibilitychange", onVisibility);
    return () => {
      cancelAnimationFrame(frame);
      document.removeEventListener("visibilitychange", onVisibility);
    };
  }, [text, visible]);

  return visible;
}
