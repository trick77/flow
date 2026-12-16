import {
  Fragment,
  useId,
  useLayoutEffect,
  useRef,
  useState,
  type KeyboardEvent,
  type ReactNode,
} from "react";
import { useTranslation } from "react-i18next";

import {
  formatDateTime,
  formatDayShort,
  formatNumber,
  formatTime,
} from "../i18n/format";
import { RecapLine, RecapNote, type Recap } from "../shell/Recap";
import { usePopup } from "../shell/useMenu";
import { useStepName } from "./Marks";
import { shownCurrent, stepKey, summary } from "./model";
import type { Order, Slip, SlipRow, Stamp } from "./order";
import "./workorder.css";

// The work order around the stream (docs/ideas/mocks/work-order.html,
// work-order-margin.html variant 3): on a pane wide enough a margin right
// beside the stream, no cards, the session's recap on top and the slip under
// it, stream and margin centred in the pane as one block; on a narrow one the
// four stations in a row with the recap line under it, above the stream.
// Which shows is the container query's, on the pane (.wo-host): both are in
// the page.

export interface WorkOrderProps {
  // The order and its slip; absent for a session without a course: the
  // recap alone stands where it always does, the column's top.
  order?: Order;
  slip?: Slip;
  recap: Recap;
  // A row's click: where the step happened. canStep: the row has
  // something to show; a row without is no button.
  onStep?: (row: SlipRow) => void;
  canStep?: (row: SlipRow) => boolean;
  // foot: a line of this page's own under the slip (a spec's: where its
  // plan goes).
  foot?: string;
  // The stream: the column stands beside it.
  children?: ReactNode;
}

// dayOf is a time's calendar day in the browser's zone, as formatDayShort
// reads it.
const dayOf = (d: Date) =>
  `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, "0")}-${String(d.getDate()).padStart(2, "0")}`;

// StampMark is a row's stamp. Done prints its time, the day instead when it
// is not today (a stamp from yesterday must not read as today's), the whole
// date and time on hover.
export function StampMark({ stamp, at }: { stamp: Stamp; at?: string }) {
  const { t } = useTranslation("course");
  if (stamp === "done") {
    if (!at)
      return (
        <span
          className="wo-stamp s-done"
          role="img"
          aria-label={t("stamp.done")}
        >
          <svg viewBox="0 0 10 10" aria-hidden="true">
            <path d="M2 5.3 4.1 7.3 8 2.8" />
          </svg>
        </span>
      );
    const d = new Date(at);
    const today = d.toDateString() === new Date().toDateString();
    return (
      <span className="wo-stamp s-done" title={formatDateTime(d)}>
        {today ? formatTime(d) : formatDayShort(dayOf(d))}
      </span>
    );
  }
  // Not reached yet: an empty box, its word for a screen reader only.
  if (stamp === "pending")
    return (
      <span className="wo-stamp s-pending">
        <span className="sr">{t("stamp.pending")}</span>
      </span>
    );
  return <span className={`wo-stamp s-${stamp}`}>{t(`stamp.${stamp}`)}</span>;
}

// UnitsCount is a units or fixes row's runs done of all, as the sidebar's
// line counts them.
function UnitsCount({ row }: { row: SlipRow }) {
  const { t } = useTranslation("course");
  if (!row.units) return null;
  return (
    <span className="wo-n">
      {t("st.units", {
        done: formatNumber(row.units.done),
        total: formatNumber(row.units.total),
      })}
    </span>
  );
}

// useMark is the line on the row where this session works: a unit shown
// in the lead's own stream, or a session of the order other than the lead.
function useMark(order: Order): string | undefined {
  const { t } = useTranslation("course");
  const here = order.here;
  if (!here) return undefined;
  const unit =
    here.unit && (here.unit.code ?? t("res.unit", { n: here.unit.n }));
  // A unit shown in the lead's stream has no page whose title names it:
  // the mark does.
  if (here.shown && unit)
    return here.unit?.title
      ? t("wo.shownTitled", { unit, title: here.unit.title })
      : t("wo.shown", { unit });
  return unit ? t("wo.hereUnit", { unit }) : t("wo.here");
}

// useFact is the current step's fact, as its marker in the stream says it.
function useFact(order: Order, slip: Slip): string | undefined {
  const { t } = useTranslation("course");
  const row = slip.at?.row;
  const cur = shownCurrent(order.course);
  if (!row || !cur || stepKey(cur) !== stepKey(row)) return undefined;
  // The owner's word carries the step: how far it goes.
  const go = order.course.go;
  if (
    go &&
    (row.id === "merge" || row.id === "release" || row.id === "deploy") &&
    (row.stamp === "running" || row.stamp === "next")
  )
    return t("wo.word", { step: t(`step.${go.through}`) });
  return summary(t, cur, {
    course: order.course,
    wait: row.stamp === "you",
  });
}

// SlipView is the slip: the order's stations top to bottom, a stamp per
// step. The same in the column and in the narrow pane's sheet.
function SlipView({
  order,
  slip,
  onStep,
  canStep,
  foot,
  className,
}: {
  order: Order;
  slip: Slip;
  onStep?: (row: SlipRow) => void;
  canStep?: (row: SlipRow) => boolean;
  foot?: string;
  className?: string;
}) {
  const { t } = useTranslation("course");
  const name = useStepName();
  const mark = useMark(order);
  const fact = useFact(order, slip);
  const earlier = slip.earlier;
  return (
    <nav
      className={className ? `wo-slip ${className}` : "wo-slip"}
      aria-label={t("wo.label")}
    >
      <div className="wo-slip-in">
        <span className="wo-lbl" aria-hidden="true">
          {t("wo.label")}
        </span>
        {slip.stations.map((st) => {
          const marked = st.here && !st.rows.some((r) => r.here);
          return (
            <section
              key={st.station}
              className={`wo-stat s-${st.stamp}${st.current ? " current" : ""}`}
              aria-label={t(`station.${st.station}`)}
            >
              <div className="wo-stat-h">
                <span className="wo-d" aria-hidden="true" />
                {t(`station.${st.station}`)}
                {marked && <span className="wo-hm">{t("wo.here")}</span>}
              </div>
              {st.rows.length > 0 && (
                <ul className="wo-rows">
                  {st.rows.map((r) => {
                    const at = slip.at?.row === r;
                    const body = (
                      <>
                        <span className="wo-nm">
                          {name(r.id, r.repo)}
                          {r.passes > 1 && (
                            <span className="wo-n">
                              {t("st.times", { n: r.passes })}
                            </span>
                          )}
                          {r.version !== undefined && (
                            <span className="wo-n">
                              {t("st.version", { n: r.version })}
                            </span>
                          )}
                          <UnitsCount row={r} />
                        </span>
                        <StampMark stamp={r.stamp} at={r.at} />
                        {at && fact && <span className="wo-f">{fact}</span>}
                        {r.here && mark && (
                          <span className="wo-f me">{mark}</span>
                        )}
                      </>
                    );
                    const cls = `wo-row s-${r.stamp}${r.here ? " here" : ""}${at ? " at" : ""}`;
                    return (
                      <li key={stepKey(r)}>
                        {onStep && canStep?.(r) ? (
                          <button
                            type="button"
                            className={cls}
                            onClick={() => onStep(r)}
                          >
                            {body}
                          </button>
                        ) : (
                          <div className={cls}>{body}</div>
                        )}
                      </li>
                    );
                  })}
                </ul>
              )}
            </section>
          );
        })}
      </div>
      {earlier && (
        <p className="wo-foot">
          {earlier.version
            ? t("wo.earlierReleased", {
                count: earlier.cycles,
                version: earlier.version,
              })
            : t("wo.earlier", { count: earlier.cycles })}
        </p>
      )}
      {foot && <p className="wo-foot">{foot}</p>}
    </nav>
  );
}

// StationsRow is the order on a narrow pane: the four stations in one row,
// the one holding the current step naming it; a click opens the slip as a
// sheet. Escape and a click outside close it, the focus goes back.
function StationsRow({
  order,
  slip,
  onStep,
  canStep,
  foot,
}: {
  order: Order;
  slip: Slip;
  onStep?: (row: SlipRow) => void;
  canStep?: (row: SlipRow) => boolean;
  foot?: string;
}) {
  const { t } = useTranslation("course");
  const name = useStepName();
  const [open, setOpen, wrap] = usePopup();
  const button = useRef<HTMLButtonElement>(null);
  const sheetId = useId();
  const at = slip.at;
  const label = at
    ? t("wo.row", {
        station: t(`station.${at.station}`),
        step: name(at.row.id, at.row.repo),
      })
    : t("wo.rowPlain");
  const onKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    if (!open || e.key !== "Escape") return;
    e.preventDefault();
    e.stopPropagation();
    setOpen(false);
    button.current?.focus();
  };
  // A row's click goes where the step happened: the sheet gives way.
  const step =
    onStep &&
    ((r: SlipRow) => {
      setOpen(false);
      onStep(r);
    });
  return (
    <div className="wo-stations" ref={wrap} onKeyDown={onKeyDown}>
      <button
        ref={button}
        type="button"
        className={at ? "wo-strow lit" : "wo-strow"}
        aria-label={label}
        aria-expanded={open}
        aria-controls={open ? sheetId : undefined}
        onClick={() => setOpen((o) => !o)}
      >
        {slip.stations.map((st, i) => {
          // The lead's own page has no mark: a unit shown in its stream
          // says so in the slip only.
          const here = st.here && !order.here?.shown;
          // On a phone only the current station keeps its name, the room
          // goes to its step; another station marked here keeps the mark.
          // With none current (all through, a release in CI) all keep it.
          const named = !at || st.current;
          return (
            <Fragment key={st.station}>
              {i > 0 && <span className="wo-ln" aria-hidden="true" />}
              <span
                className={`wo-stc s-${st.stamp}${st.current ? " current" : ""}${here ? " here" : ""}`}
              >
                <span className="wo-d" />
                <span className={named ? "wo-sn" : "wo-sn wo-sn-x"}>
                  {t(`station.${st.station}`)}
                </span>
                {st.current && at && (
                  <span className="wo-cs">
                    {/* Short of room the count wraps out of sight, before
                        the step's name is cut. */}
                    <span className="wo-cs-nm">
                      <span className="wo-cs-t">
                        {name(at.row.id, at.row.repo)}
                      </span>
                      <UnitsCount row={at.row} />
                    </span>
                    <StampMark stamp={at.row.stamp} at={at.row.at} />
                  </span>
                )}
                {here && <span className="wo-hm">{t("wo.hereShort")}</span>}
              </span>
            </Fragment>
          );
        })}
      </button>
      {open && (
        <div className="wo-sheet" id={sheetId}>
          <SlipView
            order={order}
            slip={slip}
            onStep={step}
            canStep={canStep}
            foot={foot}
            className="in-sheet"
          />
        </div>
      )}
    </div>
  );
}

// workorder.css: the six-line closed recap (label 24.5px, six lines 120px,
// foot 48px: 192.5px) and .wo-col-in's gap (16px).
const RECAP6_PX = 192.5;
const COL_GAP_PX = 16;
// workorder.css: the share .recap-note's max-height leaves the slip
// (calc(100cqh - 16px - 160px)), whatever height the slip's own content has.
// The six lines fit only beside that share: a slip shorter than it still
// counts for these 160px, or the note would get its lines and be clipped.
const SLIP_MIN_PX = 160;

// WorkOrder is the order and the recap around the stream (children).
export function WorkOrder({
  order,
  slip,
  recap,
  onStep,
  canStep,
  foot,
  children,
}: WorkOrderProps) {
  const shows = order !== undefined && slip !== undefined;
  // The column: the recap, the slip, or both; neither, no column, and the
  // stream keeps the whole pane.
  const column = shows || Boolean(recap.text);
  // Roomy: the column holds the closed recap's six lines, the gap and the
  // slip at its full own content height, never below the share the note's
  // max-height reserves for it (SLIP_MIN_PX). Measured from the column and
  // the slip alone, never from the note: the slip's height does not follow
  // the note, so the two cannot chase each other between four lines and six.
  const col = useRef<HTMLDivElement>(null);
  const [roomy, setRoomy] = useState(false);
  // Measured again on every render: the slip's rows and feet come and go
  // with the order. The ResizeObserver sees what no render brings: the
  // pane's height, a font swap rewrapping the slip.
  useLayoutEffect(() => {
    const el = col.current;
    if (!shows || !el || typeof ResizeObserver === "undefined") return;
    const slipEl = el.querySelector<HTMLElement>(".wo-slip");
    const scroller = slipEl?.querySelector<HTMLElement>(".wo-slip-in");
    if (!slipEl || !scroller) return;
    const measure = () => {
      // The slip's height with nothing clipping it: the scroller's content
      // (scrollHeight) and the slip's own chrome (its borders, the feet).
      // A hidden column (0px) grants nothing.
      const full =
        scroller.scrollHeight + (slipEl.offsetHeight - scroller.offsetHeight);
      setRoomy(
        el.clientHeight >= RECAP6_PX + COL_GAP_PX + Math.max(full, SLIP_MIN_PX),
      );
    };
    measure();
    const ro = new ResizeObserver(measure);
    // What the two numbers follow: the column's box, and the slip's content.
    // The scroller's children carry it while the slip scrolls (the slip's own
    // box then holds at what the column leaves it); its own box, while it fits.
    ro.observe(el);
    ro.observe(slipEl);
    for (const child of Array.from(scroller.children)) ro.observe(child);
    return () => ro.disconnect();
  });
  // The column stands in the frame, not the stage: it starts under the
  // header, the narrow pane's band above the stream gives way to it. It
  // follows the stage, as it stands right of the stream: reading and tab
  // order go stream, composer, then recap and slip.
  return (
    <div className="wo-frame">
      {column && (
        <div className={shows ? "wo-top" : "wo-top bare"}>
          <div className="wo-top-in">
            {shows && (
              <StationsRow
                order={order}
                slip={slip}
                onStep={onStep}
                canStep={canStep}
                foot={foot}
              />
            )}
            <RecapLine recap={recap} />
          </div>
        </div>
      )}
      <div className={column ? "wo-stage columned" : "wo-stage"}>
        {children}
      </div>
      {column && (
        <div ref={col} className={shows && roomy ? "wo-col roomy" : "wo-col"}>
          <div className="wo-col-in">
            <RecapNote recap={recap} />
            {shows && (
              <SlipView
                order={order}
                slip={slip}
                onStep={onStep}
                canStep={canStep}
                foot={foot}
              />
            )}
          </div>
        </div>
      )}
    </div>
  );
}
