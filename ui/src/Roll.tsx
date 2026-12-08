import {
  useLayoutEffect,
  useRef,
  useState,
  type ReactElement,
  type ReactNode,
} from "react";

// A roll's duration and easing: the same time whatever the height, a long
// fold rolls as briskly as a short one. The easing is index.css's
// --ease-settle; the 200 ms were tuned for the roll on their own, not taken
// from --dur-fast.
export const ROLL_MS = 200;
export const ROLL_EASING = "cubic-bezier(0.2, 0.7, 0.3, 1)";

// Only with the Web Animations API (jsdom has none) and without a wish for
// reduced motion; else the content comes and goes at once.
function canAnimate(): boolean {
  return (
    typeof Element.prototype.animate === "function" &&
    !window.matchMedia?.("(prefers-reduced-motion: reduce)").matches
  );
}

// Clipped and marked only while rolling: at rest a row's focus ring shows
// whole, and the timeline's follow knows a fold is rolling open
// (data-rolling="down") and does not chase it.
function mark(el: HTMLElement, rolling: "down" | "up" | null) {
  el.style.overflow = rolling === null ? "" : "hidden";
  if (rolling === null) el.removeAttribute("data-rolling");
  else el.setAttribute("data-rolling", rolling);
}

// Roll shows its content while open and rolls it open and closed: the
// height from what shows now to the content's (or to 0), the opacity with it.
// children is a render function: a closed roll computes nothing.
export function Roll({
  open,
  className,
  children,
}: {
  open: boolean;
  className?: string;
  children: () => ReactNode;
}): ReactElement | null {
  // Closed content stays mounted only while it rolls up: once closed its
  // rows are out of the DOM, the tab order and every query over the rows.
  // Derived while rendering, so the render that closes still holds them.
  const [prev, setPrev] = useState(open);
  const [closing, setClosing] = useState(false);
  if (open !== prev) {
    setPrev(open);
    setClosing(!open && canAnimate());
  }

  const ref = useRef<HTMLDivElement>(null);
  // The roll on the wrapper: running, or a finished roll-up holding its end
  // state until the wrapper is gone.
  const running = useRef<Animation | null>(null);
  // The frame loop that follows the content's height while rolling open.
  const frame = useRef(0);
  const untrack = () => {
    if (frame.current !== 0) cancelAnimationFrame(frame.current);
    frame.current = 0;
  };
  // The open state last rolled to: a roll that mounts open (page load, the
  // rail toggled back, a section appearing) does not roll, and StrictMode's
  // second effect run finds nothing changed either.
  const rolled = useRef(open);
  useLayoutEffect(() => {
    if (rolled.current === open) return;
    rolled.current = open;
    const el = ref.current;
    const was = running.current;
    running.current = null;
    untrack();
    if (el === null || (open && !canAnimate())) {
      was?.cancel();
      if (el !== null) mark(el, null);
      return;
    }
    // From what shows now: a fresh mount from nothing, an interrupted or
    // held roll from where it stands.
    const height =
      was !== null || !open ? el.getBoundingClientRect().height : 0;
    const opacity =
      was !== null ? Number(getComputedStyle(el).opacity) : open ? 0 : 1;
    was?.cancel();
    const from = { height: `${height}px`, opacity };
    let target = open ? el.scrollHeight : 0;
    const roll = el.animate(
      [from, { height: `${target}px`, opacity: open ? 1 : 0 }],
      // A roll-up holds its end: the unmount lands a render, and a paint,
      // after its last frame, and the wrapper would flash at full height.
      open
        ? { duration: ROLL_MS, easing: ROLL_EASING }
        : { duration: ROLL_MS, easing: ROLL_EASING, fill: "forwards" },
    );
    mark(el, open ? "down" : "up");
    running.current = roll;
    // Content that grows or shrinks while it rolls open (a row arriving,
    // "Show N more") moves the target in place, the timing runs on.
    const effect = roll.effect as KeyframeEffect | null | undefined;
    if (open && typeof effect?.setKeyframes === "function") {
      const track = () => {
        frame.current = 0;
        if (running.current !== roll) return;
        const now = el.scrollHeight;
        if (now !== target) {
          target = now;
          effect.setKeyframes([from, { height: `${now}px`, opacity: 1 }]);
        }
        frame.current = requestAnimationFrame(track);
      };
      frame.current = requestAnimationFrame(track);
    }
    roll.finished.then(
      () => {
        if (running.current !== roll) return;
        untrack();
        // A finished roll-up stays held, clipped and marked until the
        // wrapper goes.
        if (!open) {
          setClosing(false);
          return;
        }
        running.current = null;
        mark(el, null);
      },
      // Cancelled: a new roll took over, or the roll unmounted.
      () => {
        if (running.current !== roll) return;
        untrack();
        running.current = null;
        mark(el, null);
      },
    );
  }, [open]);
  // The wrapper is gone: the held roll-up goes with it, a later open mounts
  // a fresh wrapper with nothing on it.
  const shown = open || closing;
  useLayoutEffect(() => {
    if (shown) return;
    untrack();
    running.current?.cancel();
    running.current = null;
  }, [shown]);
  useLayoutEffect(
    () => () => {
      untrack();
      running.current?.cancel();
    },
    [],
  );

  if (!shown) return null;
  return (
    <div
      ref={ref}
      className={className ? `roll ${className}` : "roll"}
      inert={closing}
    >
      {children()}
    </div>
  );
}
