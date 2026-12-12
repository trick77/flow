import { useEffect, useId, useRef, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";

import type { Course, CourseStep, CourseStepId } from "../api/types.gen";
import { formatDateTime } from "../i18n/format";
import { place } from "./layout";
import {
  current,
  reach,
  short,
  summary,
  wayKind,
  ways,
  why,
  type Now,
  type Way,
} from "./model";
import "./course.css";

// Dot is a step's mark: a check when stamped, a sign for what wants a look.
export function Dot({ state }: { state: CourseStep["state"] }) {
  const glyph =
    state === "stale" || state === "overridden"
      ? "!"
      : state === "missing" || state === "refused"
        ? "×"
        : "";
  return (
    <span className="cs-dot" aria-hidden="true">
      {state === "done" ? (
        <svg viewBox="0 0 24 24">
          <path d="M5 12.5l4.5 4.5L19 7.5" />
        </svg>
      ) : (
        glyph
      )}
    </span>
  );
}

// The drawing is as wide as its box, a unit a pixel: its reasons keep their
// size at any width. The steps share the width evenly, so a step's column in
// the labels above lines up with its mark. WIDE is the width before the box
// is measured, and its widest.
const WIDE = 1200;
const Y = 30;
const RY = 26;
const LANE = 98;
const LANE_GAP = 24;

const PHASES: readonly (readonly [
  "plan" | "build" | "ship",
  readonly CourseStepId[],
])[] = [
  ["plan", ["mock", "mock_review", "plan", "plan_check"]],
  ["build", ["units", "code_review", "fixes", "gate"]],
  ["ship", ["merge", "release"]],
];

// Mark is a step's sign in the drawing.
function Mark({ state }: { state: CourseStep["state"] }) {
  switch (state) {
    case "done":
      return (
        <>
          <circle r="9" className="cl-fill" />
          <path d="M-4 .5l2.8 2.8L4.4-3" className="cl-tick" />
        </>
      );
    case "running":
      return (
        <>
          <circle r="9" className="cl-ring" />
          <circle r="3.5" className="cl-pulse" />
        </>
      );
    case "pending":
    case "off":
      return <circle r="8" className="cl-ring" />;
    case "stale":
    case "overridden":
      return (
        <>
          <circle r="9" className="cl-ring" />
          <path d="M0-4.2v4.6M0 3.8v.3" className="cl-sign" />
        </>
      );
    default:
      return (
        <>
          <circle r="9" className="cl-ring" />
          <path d="M-3.2-3.2l6.4 6.4M3.2-3.2l-6.4 6.4" className="cl-sign" />
        </>
      );
  }
}

// An arrowhead with its tip at x,y; turned 0 it points down.
function Head({ x, y, turn }: { x: number; y: number; turn: number }) {
  return (
    <path
      className="cl-head"
      d="M-4.5-8.5L4.5-8.5L0 0Z"
      transform={`translate(${x} ${y}) rotate(${turn})`}
    />
  );
}

// CourseLoops is an orchestrator session's course under the recap line: a
// mark per step, each opening what Flow saw for it, and the ways back between
// them. Two neighbours that send work back and forth form an eye, forward over
// the top and back along the bottom; a way that skips a step runs as a line
// below. Dotted: possible. Solid: taken, with its count. Amber: open now.
//
// now is where the course stands: its step carries the one mark of it, in the
// colour of what the course waits on. children go under the drawing.
export function CourseLoops({
  course,
  now,
  children,
}: {
  course: Course;
  now?: Now;
  children?: ReactNode;
}) {
  const { t } = useTranslation("course");
  // By step id: mock and fixes enter the list once they run, which shifts
  // the steps after them.
  const [open, setOpen] = useState<CourseStepId | null>(null);
  const [hot, setHot] = useState<CourseStepId | null>(null);
  const wrap = useRef<HTMLDivElement>(null);
  const box = useRef<HTMLDivElement>(null);
  const [W, setW] = useState(WIDE);

  useEffect(() => {
    const el = box.current;
    if (!el || typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(([e]) => {
      if (e.contentRect.width > 0) setW(Math.round(e.contentRect.width));
    });
    ro.observe(el);
    return () => ro.disconnect();
  }, []);
  const popId = useId();

  useEffect(() => {
    if (open === null) return;
    const onDown = (e: MouseEvent) => {
      if (!wrap.current?.contains(e.target as Node)) setOpen(null);
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") setOpen(null);
    };
    document.addEventListener("mousedown", onDown);
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("mousedown", onDown);
      document.removeEventListener("keydown", onKey);
    };
  }, [open]);

  const steps = course.steps;
  const all = ways(course);
  const { eyes, lines, lanes } = place(
    steps.map((s) => s.id),
    all,
  );
  const col = W / steps.length;
  const x = (i: number) => (i + 0.5) * col;
  const height = lanes ? LANE + (lanes - 1) * LANE_GAP + 10 : 80;
  const here = (now?.step ?? current(course))?.id;
  // The course got as far as step i, or past it.
  const last = reach(course);
  const reached = (i: number) => i <= last;
  // Narrow, the box scrolls: the step the course stands at is in sight.
  useEffect(() => {
    const scroller = box.current?.parentElement;
    const el = box.current?.querySelector<HTMLElement>("[aria-current]");
    if (!scroller || !el) return;
    scroller.scrollTo?.({
      left: el.offsetLeft - (scroller.clientWidth - el.offsetWidth) / 2,
    });
  }, [here]);
  const name = (id: CourseStepId) => t(`step.${id}`);
  const wayClass = (w: Way) =>
    `cl-way ${w.state}` +
    (hot !== null && w.from !== hot && w.to !== hot ? " dim" : "");
  const wayTitle = (w: Way) =>
    t("wayTitle", {
      from: name(w.from),
      to: name(w.to),
      why: t(`wayWhy.${wayKind(w)}`),
    });
  const wayState = (w: Way) =>
    w.state === "taken"
      ? t("wayState.taken", { n: w.count })
      : t(`wayState.${w.state}`);
  const shown = steps.find((s) => s.id === open);
  const columns = { gridTemplateColumns: `repeat(${steps.length}, 1fr)` };

  return (
    <div className="course-bar" ref={wrap}>
      <div className="cl-scroll">
        <div className="cl" ref={box}>
          {!course.guard && (
            <div className="cs-off" title={t("guardOffTitle")}>
              {t("guardOff")}
            </div>
          )}
          <div className="cl-phases" style={columns} aria-hidden="true">
            {PHASES.map(([phase, ids]) => {
              const at = steps
                .map((s, i) => (ids.includes(s.id) ? i : -1))
                .filter((i) => i >= 0);
              if (at.length === 0) return null;
              const pass = Math.max(...at.map((i) => steps[i].round));
              return (
                <span
                  key={phase}
                  style={{
                    gridColumn: `${at[0] + 1} / ${at[at.length - 1] + 2}`,
                  }}
                >
                  {t(`phase.${phase}`)}
                  {pass > 1 && <>&ensp;·&ensp;{t("pass", { n: pass })}</>}
                </span>
              );
            })}
          </div>
          <div
            className="cl-steps"
            style={columns}
            role="list"
            aria-label={t("label")}
          >
            {steps.map((s) => (
              <div
                role="listitem"
                key={s.id}
                className={"cl-st " + s.state}
                aria-current={s.id === here ? "step" : undefined}
              >
                <button
                  type="button"
                  aria-expanded={open === s.id}
                  aria-controls={open === s.id ? popId : undefined}
                  onClick={() => setOpen(open === s.id ? null : s.id)}
                  onMouseEnter={() => setHot(s.id)}
                  onMouseLeave={() => setHot(null)}
                  onFocus={() => setHot(s.id)}
                  onBlur={() => setHot(null)}
                >
                  <span className="cl-lb">{name(s.id)}</span>
                  <span className="cl-sm" title={summary(t, s)}>
                    {summary(t, s)}
                  </span>
                </button>
              </div>
            ))}
          </div>
          <svg
            className="cl-svg"
            viewBox={`0 0 ${W} ${height}`}
            role="img"
            aria-label={t("ways")}
          >
            {steps.slice(0, -1).map((s, i) => {
              const way = eyes[i];
              const on = reached(i + 1) ? " on" : "";
              if (!way)
                return (
                  <path
                    key={s.id}
                    className={"cl-track" + on}
                    d={`M${x(i) + 13} ${Y}H${x(i + 1) - 13}`}
                  />
                );
              const mid = x(i) + col / 2;
              const arc = `A${col / 2} ${RY} 0 0 1`;
              return (
                <g key={s.id}>
                  <path
                    className={"cl-track" + on}
                    d={`M${x(i)} ${Y}${arc} ${x(i + 1)} ${Y}`}
                  />
                  <g
                    className={wayClass(way)}
                    data-way={`${way.from}>${way.to}`}
                  >
                    <title>{wayTitle(way)}</title>
                    <path
                      className="cl-ln"
                      d={`M${x(i + 1)} ${Y}${arc} ${x(i)} ${Y}`}
                    />
                    <Head x={mid - 5} y={Y + RY} turn={90} />
                    {way.state !== "possible" && (
                      <g
                        className="cl-chip"
                        transform={`translate(${mid} ${Y})`}
                      >
                        <rect x="-19" y="-8" width="38" height="16" rx="8" />
                        <text y="3.8" textAnchor="middle">
                          {way.state === "open"
                            ? t("wayOpen")
                            : t("times", { n: way.count })}
                        </text>
                      </g>
                    )}
                    <text
                      className="cl-why"
                      x={mid}
                      y={Y + RY + 16}
                      textAnchor="middle"
                    >
                      {t(`wayShort.${wayKind(way)}`)}
                    </text>
                  </g>
                </g>
              );
            })}
            {lines.map(({ way, from, to, lane, dx }) => {
              const y = LANE + lane * LANE_GAP;
              const x1 = x(from);
              const x2 = x(to) + dx;
              return (
                <g
                  key={`${way.from}>${way.to}`}
                  className={wayClass(way)}
                  data-way={`${way.from}>${way.to}`}
                >
                  <title>{wayTitle(way)}</title>
                  <path
                    className="cl-ln"
                    d={`M${x1} ${Y + 14}V${y - 10}Q${x1} ${y} ${x1 - 10} ${y}H${x2 + 10}Q${x2} ${y} ${x2} ${y - 10}V${Y + 22}`}
                  />
                  <Head x={x2} y={Y + 13} turn={180} />
                  <text
                    className="cl-why"
                    x={x1 - 15}
                    y={y - 6}
                    textAnchor="end"
                  >
                    {t(`wayShort.${wayKind(way)}`)}
                    {way.state !== "possible" && " · " + wayState(way)}
                  </text>
                </g>
              );
            })}
            {steps.map((s, i) => (
              <g
                key={s.id}
                className={
                  "cl-nd " +
                  s.state +
                  (s.id === here ? " here" + (now ? " m-" + now.mode : "") : "")
                }
                transform={`translate(${x(i)} ${Y})`}
              >
                {s.id === here && <circle r="15" className="cl-halo" />}
                <Mark state={s.state} />
              </g>
            ))}
          </svg>
        </div>
      </div>
      {children}
      {shown && (
        <div
          id={popId}
          className="cs-pop"
          role="region"
          aria-label={name(shown.id)}
        >
          <h4>
            <span className={shown.state}>
              <Dot state={shown.state} />
            </span>
            {name(shown.id)}
            <span className={"w c-" + shown.state}>
              {t(`state.${shown.state}`)}
            </span>
          </h4>
          {shown.state === "pending" ? (
            <p className="cs-why">{t("nothingYet")}</p>
          ) : (
            <dl>
              <dt>{t("fact")}</dt>
              <dd>{summary(t, shown)}</dd>
              <dt>{t("source")}</dt>
              <dd>{t(`sourceOf.${shown.id}`)}</dd>
              {shown.round > 1 && (
                <>
                  <dt>{t("roundRow")}</dt>
                  <dd>{shown.round}</dd>
                </>
              )}
              {shown.commit && (
                <>
                  <dt>{t("commit")}</dt>
                  <dd className="cs-sha">{short(shown.commit)}</dd>
                </>
              )}
              {shown.level && (
                <>
                  <dt>{t("level")}</dt>
                  <dd>{shown.level}</dd>
                </>
              )}
              {shown.at && (
                <>
                  <dt>{t("time")}</dt>
                  <dd>{formatDateTime(new Date(shown.at))}</dd>
                </>
              )}
            </dl>
          )}
          {why(t, shown) && <p className="cs-why">{why(t, shown)}</p>}
          {all.some((w) => w.from === shown.id) && (
            <ul className="cs-ways" aria-label={t("ways")}>
              {all
                .filter((w) => w.from === shown.id)
                .map((w) => (
                  <li key={w.to} className={w.state}>
                    {t("wayFrom", {
                      to: name(w.to),
                      why: t(`wayWhy.${wayKind(w)}`),
                    })}
                    <span>{wayState(w)}</span>
                  </li>
                ))}
            </ul>
          )}
          <p className="cs-src">{t("footnote")}</p>
        </div>
      )}
    </div>
  );
}
