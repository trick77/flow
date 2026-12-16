import {
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
  type KeyboardEvent,
  type RefObject,
} from "react";
import { createPortal } from "react-dom";
import { Trans, useTranslation } from "react-i18next";

import type { SessionKind } from "../api/types.gen";
import type { composer } from "../i18n/locales/en/composer";
import { Icon } from "../shell/Icon";
import {
  KIND_NODES,
  KIND_TABS,
  KindDiagram,
  type KindTab,
} from "./kindDiagrams";

// Below this width the panel is a modal bottom sheet, above it a popover.
export const KIND_INFO_SHEET = "(max-width: 759.98px)";

type InfoKey = Extract<keyof typeof composer, `kindInfo${string}`>;
type Station = "planning" | "workshop" | "inspection" | "shipping";

const TAB_KEY: Record<KindTab, string> = {
  order: "Order",
  spec: "Spec",
  orch: "Orch",
};

// A box's detail: its station (none for the message) and whether it has a
// line for you. Its texts are kindInfo<Tab><Key>Name|Who|What|You.
type Detail = { key: string; station: Station | null; you: boolean };

const DETAILS: Record<KindTab, Record<string, Detail>> = {
  order: {
    message: { key: "Message", station: null, you: true },
    planning: { key: "Planning", station: "planning", you: true },
    readyspec: { key: "ReadySpec", station: "planning", you: true },
    workshop: { key: "Workshop", station: "workshop", you: true },
    inspection: { key: "Inspection", station: "inspection", you: false },
    shipping: { key: "Shipping", station: "shipping", you: true },
    shipped: { key: "Shipped", station: "shipping", you: false },
  },
  spec: {
    mock: { key: "Mock", station: "planning", you: true },
    mockreview: { key: "MockReview", station: "planning", you: true },
    plan: { key: "Plan", station: "planning", you: true },
    plancheck: { key: "PlanCheck", station: "planning", you: true },
    readyspec: { key: "ReadySpec", station: "planning", you: true },
  },
  orch: {
    readyspec: { key: "ReadySpec", station: "planning", you: true },
    brief: { key: "Brief", station: "workshop", you: true },
    build: { key: "Build", station: "workshop", you: true },
    check: { key: "Check", station: "workshop", you: false },
    review: { key: "Review", station: "inspection", you: false },
    fixes: { key: "Fixes", station: "workshop", you: false },
    merge: { key: "Merge", station: "shipping", you: true },
    release: { key: "Release", station: "shipping", you: true },
  },
};

const key = (s: string) => `kindInfo${s}` as InfoKey;

// What Tab and Shift+Tab move between inside the sheet: no inactive tab, no
// hidden Back button, nothing in a hidden tab.
const FOCUSABLE = "button:not(:disabled), [tabindex]";
function focusables(root: HTMLElement): (HTMLElement | SVGElement)[] {
  return [...root.querySelectorAll<HTMLElement | SVGElement>(FOCUSABLE)].filter(
    (el) =>
      el.getAttribute("tabindex") !== "-1" && el.closest("[inert]") === null,
  );
}

// KindInfo explains Spec and Build: a tab per diagram, and under it the
// tab's general sentences or the selected box's detail. A popover beside the
// switch from 760px width, a modal bottom sheet below. The panel is as tall
// as the current tab; the popover's top is set for the tallest tab, so its
// top edge stays put on a tab change. Within a tab all details share one
// grid cell: a selection changes no height.
export function KindInfo({
  id,
  sheet,
  kind,
  anchor,
  portal,
  onClose,
}: {
  id: string;
  sheet: boolean;
  // The switch's kind: a change moves the row under the composer.
  kind: SessionKind;
  // The row with the switch: the popover is placed against it.
  anchor: RefObject<HTMLElement | null>;
  // The sheet's layer in document.body, counted as inside by the caller.
  portal: RefObject<HTMLDivElement | null>;
  onClose: () => void;
}) {
  const { t } = useTranslation("composer");
  const { t: tc } = useTranslation("course");
  const base = useId();
  const titleId = `${base}-title`;
  const tabId = (k: KindTab) => `${base}-tab-${k}`;
  const paneId = (k: KindTab) => `${base}-pane-${k}`;
  const detailId = (k: KindTab) => `${base}-detail-${k}`;

  const [tab, setTab] = useState<KindTab>("order");
  const [selected, setSelected] = useState<string | null>(null);
  const panel = useRef<HTMLDivElement>(null);
  const tabs = useRef<Partial<Record<KindTab, HTMLButtonElement | null>>>({});
  const panes = useRef<Partial<Record<KindTab, HTMLDivElement | null>>>({});
  // The popover's placing, while there is one.
  const replace = useRef<(() => void) | null>(null);

  const values = {
    plan: t("modePlan"),
    auto: t("modeAuto"),
  };

  const box = (k: KindTab, node: string) =>
    panes.current[k]?.querySelector<SVGElement>(`[data-node="${node}"]`) ??
    null;

  // Opening puts the focus on the selected tab; so does a change between
  // popover and sheet, which builds the panel anew (the tab and the
  // selection stay, they live here).
  useEffect(() => {
    panel.current
      ?.querySelector<HTMLElement>('.ktab[aria-selected="true"]')
      ?.focus();
  }, [sheet]);

  // The sheet is modal: the app behind it is inert while it is open.
  useEffect(() => {
    if (!sheet) return;
    const layer = portal.current;
    const root = document.getElementById("root");
    const behind = root
      ? [root]
      : [...document.body.children].filter(
          (el) => el !== layer && !(layer && el.contains(layer)),
        );
    const had = behind.map((el) => el.hasAttribute("inert"));
    for (const el of behind) el.setAttribute("inert", "");
    return () =>
      behind.forEach((el, i) => {
        if (!had[i]) el.removeAttribute("inert");
      });
  }, [sheet, portal]);

  // The popover: under the switch when its tallest tab fits there, else
  // moved up, as far as 12px under the view's header; centred on the
  // composer column and kept 16px inside the main area.
  useLayoutEffect(() => {
    if (sheet) return;
    const el = panel.current;
    const row = anchor.current;
    if (!el || !row) return;
    const place = () => {
      const vw = document.documentElement.clientWidth || window.innerWidth;
      const vh = document.documentElement.clientHeight || window.innerHeight;
      const main = row.closest(".main")?.getBoundingClientRect();
      const area =
        main && main.width > 0
          ? { left: main.left, right: main.right }
          : { left: 0, right: vw };
      const width = Math.max(0, Math.min(930, area.right - area.left - 32));
      const column = (row.closest(".kind") ?? row).getBoundingClientRect();
      const centre = column.left + column.width / 2;
      const left = Math.max(
        area.left + 16,
        Math.min(centre - width / 2, area.right - 16 - width),
      );
      el.style.width = `${width}px`;
      el.style.left = `${left}px`;
      // The panel's height with the tallest tab in place, the hidden ones
      // lying at the current one's width. Summed from its parts: dropping
      // the max-height to read it would put the body's scroll back to the
      // top on a low viewport.
      const heights = Object.values(panes.current).map(
        (p) => p?.offsetHeight ?? 0,
      );
      const head = el.querySelector<HTMLElement>(".kinfo-h");
      const body = el.querySelector<HTMLElement>(".kinfo-body");
      // The body's padding and border: its offsetHeight minus its content.
      const content = el.querySelector<HTMLElement>(".kpanes");
      const bodyChrome =
        body && content
          ? body.offsetHeight -
            body.clientHeight +
            body.scrollHeight -
            content.offsetHeight
          : 0;
      const height =
        el.offsetHeight -
        el.clientHeight +
        (head?.offsetHeight ?? 0) +
        bodyChrome +
        Math.max(0, ...heights);
      const header = row
        .closest("section.view")
        ?.querySelector(".hdr")
        ?.getBoundingClientRect().bottom;
      const floor = Math.max(header ?? 0, 0) + 12;
      const limit = vh - 8;
      let top = row.getBoundingClientRect().bottom + 10;
      if (top + height > limit) top = Math.max(floor, limit - height);
      el.style.top = `${top}px`;
      el.style.maxHeight = `${Math.max(240, limit - top)}px`;
    };
    replace.current = place;
    place();
    let live = true;
    void document.fonts?.ready.then(() => {
      if (live) place();
    });
    // Fixed to the viewport: a scroll of the page under the switch moves it;
    // the panel's own scrolling (body, diagram) does not.
    const onScroll = (e: Event) => {
      if (!el.contains(e.target as Node)) place();
    };
    window.addEventListener("resize", place);
    window.addEventListener("scroll", onScroll, true);
    // The main area changes width with the sidebar, not only the window. The
    // row moves with no scroll or resize when what lies above it in the
    // view changes size: the question's text, the spacer, which gives up
    // height when the spec shelf under the composer comes and goes.
    let observer: ResizeObserver | undefined;
    const main = row.closest(".main");
    if (typeof ResizeObserver === "function") {
      observer = new ResizeObserver(place);
      if (main) observer.observe(main);
      const view = row.closest("section.view");
      for (const above of view?.querySelectorAll(
        ".new-start__spacer, .empty-start, .new-start__dock",
      ) ?? [])
        observer.observe(above);
    }
    return () => {
      live = false;
      replace.current = null;
      window.removeEventListener("resize", place);
      window.removeEventListener("scroll", onScroll, true);
      observer?.disconnect();
      for (const p of ["top", "left", "width", "maxHeight"] as const)
        el.style[p] = "";
    };
  }, [sheet, anchor]);

  // Spec or Build changes the view around the switch in the same commit:
  // placed again before it is painted.
  useLayoutEffect(() => {
    replace.current?.();
  }, [kind]);

  // A selected box in a diagram that scrolls sideways comes to the centre.
  useEffect(() => {
    if (!selected) return;
    const node = box(tab, selected);
    const wrap = node?.closest(".kdiagram");
    if (
      node &&
      wrap &&
      wrap.scrollWidth > wrap.clientWidth &&
      typeof node.scrollIntoView === "function"
    )
      node.scrollIntoView({ inline: "center", block: "nearest" });
  }, [tab, selected]);

  const changeTab = (k: KindTab) => {
    if (k === tab) return;
    setTab(k);
    setSelected(null);
  };

  // Clearing a selection puts the focus back on the box it was.
  const clear = () => {
    const was = selected;
    setSelected(null);
    if (was) box(tab, was)?.focus();
  };

  const onTabKey = (e: KeyboardEvent<HTMLDivElement>) => {
    const at = KIND_TABS.indexOf(tab);
    let next: number;
    if (e.key === "ArrowRight") next = (at + 1) % KIND_TABS.length;
    else if (e.key === "ArrowLeft")
      next = (at - 1 + KIND_TABS.length) % KIND_TABS.length;
    else if (e.key === "Home") next = 0;
    else if (e.key === "End") next = KIND_TABS.length - 1;
    else return;
    e.preventDefault();
    changeTab(KIND_TABS[next]);
    tabs.current[KIND_TABS[next]]?.focus();
  };

  // Escape clears a selection first, then closes; in the sheet Tab stays
  // inside. Reports whether it took the key.
  const onKey = (e: {
    key: string;
    shiftKey: boolean;
    preventDefault: () => void;
  }) => {
    if (e.key === "Escape") {
      e.preventDefault();
      if (selected) clear();
      else onClose();
      return true;
    }
    if (!sheet || e.key !== "Tab" || !panel.current) return false;
    const list = focusables(panel.current);
    if (list.length === 0) return false;
    const first = list[0];
    const last = list[list.length - 1];
    const at = document.activeElement;
    if (e.shiftKey && (at === first || !panel.current.contains(at))) {
      e.preventDefault();
      last.focus();
    } else if (!e.shiftKey && (at === last || !panel.current.contains(at))) {
      e.preventDefault();
      first.focus();
    }
    return false;
  };

  const onKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    if (onKey(e)) e.stopPropagation();
  };

  // A click on text or the diagram's background drops the focus to the
  // page (in Safari a click on a button too): the keys are heard on the
  // document then. One a later popup took first is left to it.
  const latest = useRef(onKey);
  useLayoutEffect(() => {
    latest.current = onKey;
  });
  useEffect(() => {
    const onDocKey = (e: globalThis.KeyboardEvent) => {
      if (e.defaultPrevented) return;
      if (panel.current?.contains(e.target as Node)) return;
      latest.current(e);
    };
    document.addEventListener("keydown", onDocKey);
    return () => document.removeEventListener("keydown", onDocKey);
  }, []);

  const dialog = (
    <div
      ref={panel}
      id={id}
      className={sheet ? "kinfo kinfo-sheet" : "kinfo"}
      role="dialog"
      aria-labelledby={titleId}
      aria-modal={sheet ? true : undefined}
      onKeyDown={onKeyDown}
    >
      <div className="kinfo-h">
        <div className="kinfo-top">
          <h3 id={titleId}>{t("kindInfoTitle")}</h3>
          <button
            type="button"
            className="kinfo-x"
            aria-label={t("kindInfoClose")}
            onClick={onClose}
          >
            <Icon name="x" />
          </button>
        </div>
        <div className="ktab-row">
          <div
            className="ktabs"
            role="tablist"
            aria-label={t("kindInfoTabs")}
            onKeyDown={onTabKey}
          >
            {KIND_TABS.map((k) => (
              <button
                key={k}
                ref={(el) => {
                  tabs.current[k] = el;
                }}
                id={tabId(k)}
                type="button"
                role="tab"
                className="ktab"
                aria-selected={k === tab}
                aria-controls={paneId(k)}
                tabIndex={k === tab ? 0 : -1}
                onClick={() => changeTab(k)}
              >
                {t(key(`Tab${TAB_KEY[k]}`))}
              </button>
            ))}
          </div>
          <p className="khint">{t("kindInfoHint")}</p>
        </div>
      </div>
      <div className="kinfo-body">
        <div className="kpanes">
          {KIND_TABS.map((k) => {
            const on = k === tab;
            const picked = on ? selected : null;
            return (
              <div
                key={k}
                ref={(el) => {
                  panes.current[k] = el;
                }}
                id={paneId(k)}
                className={on ? "kpane" : "kpane kd-off"}
                role={on ? "tabpanel" : undefined}
                aria-labelledby={on ? tabId(k) : undefined}
                aria-hidden={on ? undefined : true}
                inert={!on}
              >
                <KindDiagram
                  tab={k}
                  selected={picked}
                  onSelect={(node) =>
                    setSelected((s) => (s === node ? null : node))
                  }
                  detailId={detailId(k)}
                />
                <div className="kdetail" id={detailId(k)} aria-live="polite">
                  <div
                    className={picked ? "kd-general kd-off" : "kd-general"}
                    aria-hidden={picked ? true : undefined}
                  >
                    {[1, 2, 3].map((n) => (
                      <p key={n}>
                        <Trans
                          t={t}
                          i18nKey={key(`${TAB_KEY[k]}General${n}`)}
                          components={{ b: <b /> }}
                        />
                      </p>
                    ))}
                  </div>
                  {KIND_NODES[k].map((node) => {
                    const d = DETAILS[k][node];
                    const shown = picked === node;
                    const text = (field: string) =>
                      t(key(`${TAB_KEY[k]}${d.key}${field}`), values);
                    return (
                      <div
                        key={node}
                        className={shown ? "kd-node" : "kd-node kd-off"}
                        aria-hidden={shown ? undefined : true}
                      >
                        <div className="kd-top">
                          <h4>{text("Name")}</h4>
                          {d.station && (
                            <span className="kd-station">
                              {tc(`station.${d.station}`)}
                            </span>
                          )}
                          <span className="grow" />
                          <button
                            type="button"
                            className="kd-back"
                            aria-label={t("kindInfoBackLabel")}
                            tabIndex={shown ? undefined : -1}
                            onClick={clear}
                          >
                            <Icon name="back" />
                            {t("kindInfoBack")}
                          </button>
                        </div>
                        <dl className="kd-rows">
                          <dt>{t("kindInfoWho")}</dt>
                          <dd>{text("Who")}</dd>
                          <dt>{t("kindInfoWhat")}</dt>
                          <dd>{text("What")}</dd>
                          {d.you && (
                            <>
                              <dt>{t("kindInfoYou")}</dt>
                              <dd>{text("You")}</dd>
                            </>
                          )}
                        </dl>
                      </div>
                    );
                  })}
                </div>
              </div>
            );
          })}
        </div>
      </div>
    </div>
  );

  if (!sheet) return dialog;
  return createPortal(
    <div ref={portal} className="kinfo-layer">
      <div className="kinfo-scrim" aria-hidden="true" onClick={onClose} />
      {dialog}
    </div>,
    document.body,
  );
}
