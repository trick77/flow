import {
  useLayoutEffect,
  useRef,
  useState,
  type ReactElement,
  type ReactNode,
} from "react";

// A roll's duration and easing (index.css's --ease-settle): the same time
// whatever the height, a long fold rolls as briskly as a short one.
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
    if (el === null || (open && !canAnimate())) {
      was?.cancel();
      if (el !== null) el.style.overflow = "";
      return;
    }
    // From what shows now: a fresh mount from nothing, an interrupted or
    // held roll from where it stands.
    const height =
      was !== null || !open ? el.getBoundingClientRect().height : 0;
    const opacity =
      was !== null ? Number(getComputedStyle(el).opacity) : open ? 0 : 1;
    was?.cancel();
    const roll = el.animate(
      [
        { height: `${height}px`, opacity },
        { height: `${open ? el.scrollHeight : 0}px`, opacity: open ? 1 : 0 },
      ],
      // A roll-up holds its end: the unmount lands a render, and a paint,
      // after its last frame, and the wrapper would flash at full height.
      open
        ? { duration: ROLL_MS, easing: ROLL_EASING }
        : { duration: ROLL_MS, easing: ROLL_EASING, fill: "forwards" },
    );
    // Clipped only while rolling: at rest a row's focus ring shows whole.
    el.style.overflow = "hidden";
    running.current = roll;
    roll.finished.then(
      () => {
        if (running.current !== roll) return;
        // A finished roll-up stays held and clipped until the wrapper goes.
        if (!open) {
          setClosing(false);
          return;
        }
        running.current = null;
        el.style.overflow = "";
      },
      // Cancelled: a new roll took over, or the roll unmounted.
      () => {
        if (running.current !== roll) return;
        running.current = null;
        el.style.overflow = "";
      },
    );
  }, [open]);
  // The wrapper is gone: the held roll-up goes with it, a later open mounts
  // a fresh wrapper with nothing on it.
  const shown = open || closing;
  useLayoutEffect(() => {
    if (shown) return;
    running.current?.cancel();
    running.current = null;
  }, [shown]);
  useLayoutEffect(() => () => running.current?.cancel(), []);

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
