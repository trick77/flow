import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useId,
  useMemo,
  useRef,
  useState,
  type CSSProperties,
  type FormEvent,
  type KeyboardEvent as ReactKeyboardEvent,
  type ReactNode,
} from "react";
import { createPortal } from "react-dom";
import type { TFunction } from "i18next";
import { useTranslation } from "react-i18next";

import { markSessionSeen } from "../api";
import type {
  CourseUnit,
  ErrorCode,
  Project,
  Schedule,
  SessionSummary,
  SidebarGrouping,
  Signal,
} from "../api/types.gen";
import {
  formatClock,
  formatDuration,
  formatNumber,
  formatTimeSpan,
} from "../i18n/format";
import { Roll } from "../Roll";
import { knownSchedule, scheduleAttention } from "../schedules/parts";
import { signalAttention } from "../signals/parts";
import { ProjectBadge } from "../shell/ProjectBadge";
import { SIDEBAR_ID } from "../shell/drawer";
import { Icon, type IconName } from "../shell/Icon";
import { useMediaQuery } from "../shell/useMediaQuery";
import { useMenu, usePopup, type PopupState } from "../shell/useMenu";
import { focusables, trapTab, useModal } from "../shell/useModal";
import { KindIcon } from "../shell/KindIcon";
import { useSessionTitle } from "../shell/sessionTitle";
import {
  currentSpecId,
  isSpec,
  specFrozen,
  specReady,
  useSpecFacts,
} from "../shell/specs";
import { UserMenu } from "../shell/UserMenu";
import { useRecapCard } from "./RecapCard";
import {
  byLastUse,
  childBusy,
  cutRows,
  endedSpec,
  hasLines,
  holdInProject,
  holdInStatus,
  isBusy,
  isSettled,
  layoutByProject,
  layoutByStatus,
  lastUse,
  nest,
  orderRows,
  QUIET_LIMIT,
  rowSection,
  rowStatus,
  SHOWN_ORDER,
  sectionOf,
  shelved,
  shownEnded,
  startedLines,
  subagentUnits,
  waitsSince,
  type Hold,
  type Row,
  type SectionId,
} from "./group";
import { lineTwo, type LineTwo, type StationLine, type Work } from "./lineTwo";
import { RelativeTime, useMinuteClock } from "./RelativeTime";
import { ProjectLauncher } from "./ProjectLauncher";
import { isScratch } from "./scratch";
import { SearchPalette } from "./SearchPalette";
import { isSearchShortcut, shortcutKey } from "./shortcut";
import {
  shownStatus,
  showsTime,
  statusClass,
  statusKey,
  type RowState,
} from "./status";
import { useFolds } from "./useFolds";
import { useHold } from "./useHold";
import "./sidebar.css";

const sectionKeys = {
  needs: "sectionNeeds",
  working: "sectionWorking",
  done: "sectionDone",
  idle: "sectionIdle",
} as const satisfies Record<SectionId, string>;

// RowStatus is the row's top right: the status word, or for an idle or a
// seen done row how long ago its last activity was (showsTime). A row at
// rest (on the shelf, a built spec) always shows its time: its word is moot.
function RowStatus({
  status,
  unseen,
  at,
  onShelf,
  ready = false,
  since,
}: {
  status: RowState;
  unseen: boolean;
  at: string;
  onShelf: boolean;
  // since: when the row began to wait, shown in place of the word where the
  // section says already that it waits.
  since?: string;
  // ready: an approved spec (specReady) says so in place of the time.
  ready?: boolean;
}) {
  const { t } = useTranslation("sidebar");
  if (showsTime({ status, unseen }) || onShelf) {
    return ready ? (
      <span className="st-ready">{t("statusReady")}</span>
    ) : (
      <RelativeTime className="s-time" at={at} />
    );
  }
  if (since !== undefined) {
    return (
      <span className={`status ${statusClass(status)} s-since`}>
        <span className="sr">{t(statusKey(status))}</span>
        <RelativeTime at={since} />
      </span>
    );
  }
  return (
    <span className={`status ${statusClass(status)}`}>
      {t(statusKey(status))}
    </span>
  );
}

// RowActionHandlers are a row's actions; without them a row has none.
interface RowActionHandlers {
  onPin: (id: string, pinned: boolean) => void;
  onSettle: (id: string, settled: boolean) => void;
  onRename: (id: string, title: string) => void;
  onArchive: (id: string) => void;
}

// MENU_ROOM is about a row menu's height with all its items; MENU_GAP its
// distance from the button.
const MENU_ROOM = 170;
const MENU_GAP = 4;

// RowMenu is a row's actions behind one button over its status cell, shown
// on hover or focus (always without hover): Mark done, Pin, Rename, then
// Archive. The menu goes on the body, fixed under the button (over it
// when there is no room below): the list scrolls and would clip it; a
// scroll that moves the button (the list's, an ancestor's, the page's) or a
// resize closes it, never one elsewhere (the timeline following a streaming
// turn). open: the Sidebar's one row whose menu is
// open. Rename asks for the title first (onRename). busy: the session or one
// it started waits for the owner or works.
function RowMenu({
  session,
  busy,
  handlers,
  open,
  onOpen,
  onRename,
  archiveOnly = false,
}: {
  session: SessionSummary;
  busy: boolean;
  handlers: RowActionHandlers;
  open: boolean;
  onOpen: (open: boolean) => void;
  onRename: () => void;
  // Only Archive: a child line's one action (an open revision under its
  // build).
  archiveOnly?: boolean;
}) {
  const { t } = useTranslation("sidebar");
  const state: PopupState = [
    open,
    (v) => onOpen(typeof v === "function" ? v(open) : v),
  ];
  const { setOpen, wrap, menu, button, onKeyDown } = useMenu({
    state,
    portal: true,
  });
  const pinned = session.pinned === true;
  const settled = isSettled(session);

  // Where the menu goes, set as it opens: under the button, over it when
  // the room below is short of the menu's height and above is more.
  const [at, setAt] = useState<CSSProperties>({});
  const place = (b: DOMRect): CSSProperties => {
    const right = window.innerWidth - b.right;
    const below = window.innerHeight - b.bottom;
    return below < MENU_ROOM && b.top > below
      ? { right, bottom: window.innerHeight - b.top + MENU_GAP }
      : { right, top: b.bottom + MENU_GAP };
  };

  useEffect(() => {
    if (!open) return;
    const close = (e: Event) => {
      if (e.type === "scroll") {
        const at = e.target;
        const b = button.current;
        const moves =
          at === document ||
          at === window ||
          (at instanceof Node && b !== null && at.contains(b));
        if (!moves) return;
      }
      onOpen(false);
    };
    window.addEventListener("scroll", close, true);
    window.addEventListener("resize", close);
    return () => {
      window.removeEventListener("scroll", close, true);
      window.removeEventListener("resize", close);
    };
  }, [open, onOpen, button]);

  const item = (
    label: string,
    icon: IconName,
    run: () => void,
    danger = false,
  ) => (
    <button
      type="button"
      className={danger ? "opt danger" : "opt"}
      role="menuitem"
      onClick={() => {
        setOpen(false);
        button.current?.focus();
        run();
      }}
    >
      <Icon name={icon} />
      <span className="grow">{label}</span>
    </button>
  );
  return (
    <div className="row-menu" ref={wrap} onKeyDown={onKeyDown}>
      <button
        ref={button}
        type="button"
        className="icon-btn row-menu-btn"
        aria-label={t("rowActions")}
        title={t("rowActions")}
        aria-haspopup="menu"
        aria-expanded={open}
        onClick={(e) => {
          if (!open) setAt(place(e.currentTarget.getBoundingClientRect()));
          setOpen(!open);
        }}
      >
        <Icon name="moreVertical" />
      </button>
      {open &&
        createPortal(
          <div
            className="pop row-pop"
            role="menu"
            aria-label={t("rowActions")}
            ref={menu}
            style={at}
          >
            {/* Nothing that waits for the owner or works is put out of sight
                by hand, nor a spec ready to build: no Mark done. Reopen
                stays. */}
            {!archiveOnly && (
              <>
                {(settled || (!busy && !specReady(session))) &&
                  item(t(settled ? "unsettle" : "settle"), "check", () =>
                    handlers.onSettle(session.id, !settled),
                  )}
                {item(t(pinned ? "unpin" : "pin"), "pin", () =>
                  handlers.onPin(session.id, !pinned),
                )}
                {item(t("rename"), "edit", onRename)}
                <div className="pop-sep" role="separator" />
              </>
            )}
            {item(
              t("archiveRow"),
              "archive",
              () => handlers.onArchive(session.id),
              true,
            )}
          </div>,
          document.body,
        )}
    </div>
  );
}

// RenameDialog asks for a session's new title, the old one in the field:
// Save or Enter saves, Cancel, Escape or a click beside it keeps the title.
// An empty or unchanged title sends nothing; while the title is pending the
// field holds the first message's line, and saving it unchanged keeps it.
// The helper's title arriving while the field is untouched replaces the
// line in it: a Save then must not put the stale line over the helper's.
function RenameDialog({
  title,
  pending,
  onSave,
  onClose,
}: {
  title: string;
  pending: boolean;
  onSave: (title: string) => void;
  onClose: () => void;
}) {
  const { t } = useTranslation("sidebar");
  const titleId = useId();
  // seed is the title the field started from (at open, or re-seeded).
  const [seed, setSeed] = useState(title);
  const [draft, setDraft] = useState(title);
  const { dialog, first, onKeyDown, scrim } = useModal<
    HTMLFormElement,
    HTMLInputElement
  >(onClose);
  if (title !== seed && draft === seed) {
    setSeed(title);
    setDraft(title);
  }
  const submit = (e: FormEvent) => {
    e.preventDefault();
    const next = draft.trim();
    onClose();
    if (next === "") return;
    if (next !== seed.trim()) {
      if (next !== title) onSave(next);
    } else if (pending && seed === title) {
      onSave(next);
    }
  };
  return createPortal(
    <div className="rn-scrim" {...scrim}>
      <form
        ref={dialog}
        className="rn-dialog"
        tabIndex={-1}
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        onSubmit={submit}
        onKeyDown={onKeyDown}
      >
        <h2 id={titleId} className="rn-title">
          {t("renameTitle")}
        </h2>
        <input
          ref={first}
          className="input"
          type="text"
          autoComplete="off"
          aria-label={t("renameLabel")}
          value={draft}
          onFocus={(e) => e.currentTarget.select()}
          onChange={(e) => setDraft(e.target.value)}
        />
        <div className="rn-actions">
          <button type="button" className="btn" onClick={onClose}>
            {t("cancel")}
          </button>
          <button type="submit" className="btn primary">
            {t("save")}
          </button>
        </div>
      </form>
    </div>,
    // In .app, not body: the scrim reads --sidebar-w / --rail-w from it.
    document.querySelector(".app") ?? document.body,
  );
}

// keyFocus: a focus the keyboard moved, not one the browser gave back (a
// window switch, after a click): only that arms the recap card.
const keyFocus = (el: HTMLElement) => el.matches(":focus-visible");

// How long the pointer (or the focus) rests on what opens a session before the
// session is read ahead: a pointer crossing the list asks for nothing.
const WARM_DELAY = 60;

// Warmer hears of what opens a session: the pointer or the focus came to it
// (enter), left it, or it is pressed.
interface Warmer {
  enter: (s: SessionSummary, el: HTMLElement) => void;
  leave: (id: string) => void;
  press: (s: SessionSummary) => void;
}

const NO_WARMER: Warmer = { enter() {}, leave() {}, press() {} };
const Warm = createContext<Warmer>(NO_WARMER);

// useWarmer tells of the sessions to read ahead (onWarm) and of those left
// again (onCancel).
function useWarmer(
  onWarm: ((s: SessionSummary) => void) | undefined,
  onCancel: ((sessionId: string) => void) | undefined,
): Warmer {
  const told = useRef({ onWarm, onCancel });
  useEffect(() => {
    told.current = { onWarm, onCancel };
  });
  // By session: the timer of one rested on, "warm" once told.
  const at = useRef(new Map<string, ReturnType<typeof setTimeout> | "warm">());
  const drop = useCallback((id: string) => {
    const was = at.current.get(id);
    at.current.delete(id);
    if (was !== "warm") clearTimeout(was);
    return was;
  }, []);
  useEffect(() => {
    const held = at.current;
    return () => [...held.keys()].forEach(drop);
  }, [drop]);
  return useMemo(
    () => ({
      enter: (s, el) => {
        if (at.current.has(s.id)) return;
        const timer = setTimeout(() => {
          at.current.delete(s.id);
          // The row left the list while the timer ran.
          if (!el.isConnected || !told.current.onWarm) return;
          at.current.set(s.id, "warm");
          told.current.onWarm(s);
        }, WARM_DELAY);
        at.current.set(s.id, timer);
      },
      leave: (id) => {
        if (drop(id) === "warm") told.current.onCancel?.(id);
      },
      press: (s) => {
        drop(s.id);
        if (!told.current.onWarm) return;
        at.current.set(s.id, "warm");
        told.current.onWarm(s);
      },
    }),
    [drop],
  );
}

// LiveLead is a running session's last line: what its turn does (the helper
// model's few words, once there are some) and how long it has run (on the
// sidebar's minute clock), what is queued behind it, its background tasks.
function LiveLead({ lead }: { lead: Extract<LineTwo, { kind: "live" }> }) {
  const { t } = useTranslation("sidebar");
  const clock = useMinuteClock();
  const parts: string[] = [];
  if (lead.turnStartedAt) {
    // Under a minute (or ahead of the clock's last tick) it just started.
    const span = clock - Date.parse(lead.turnStartedAt);
    if (lead.doing) {
      // What it does leads; how long it runs follows, from a minute on.
      parts.push(lead.doing);
      if (span >= 60_000) parts.push(formatClock(span, true));
    } else {
      parts.push(
        span >= 60_000
          ? t("liveTurn", { time: formatClock(span, true) })
          : t("liveTurnNew"),
      );
    }
  }
  if (lead.queued > 0) {
    parts.push(t("liveQueued", { n: formatNumber(lead.queued) }));
  }
  if (lead.bg > 0) {
    parts.push(t("liveBg", { count: lead.bg, n: formatNumber(lead.bg) }));
  }
  const text = parts.join(t("liveSeparator"));
  return (
    <span className="s-lead live" title={text}>
      {text}
    </span>
  );
}

// turnStart is when what a working row does began: its own turn, else that of
// a session it started. Undefined while only background tasks run.
const turnStart = (row: Row): string | undefined => {
  const runs = (s: SessionSummary) =>
    s.status === "working" || s.status === "queued";
  return [row.session, ...row.children].find(runs)?.turnStartedAt;
};

// Elapsed is how long a turn runs, on the sidebar's minute clock.
function Elapsed({ at }: { at?: string }) {
  const { t } = useTranslation("sidebar");
  const clock = useMinuteClock();
  const span = at === undefined ? NaN : clock - Date.parse(at);
  if (Number.isNaN(span)) return null;
  return (
    <span className="s-time">
      {span < 60_000 ? t("timeNow") : formatClock(span, true)}
    </span>
  );
}

// LineLead is the lead of a row's last line (lineTwo), one line, cut with an
// ellipsis.
function LineLead({ lead }: { lead: LineTwo }) {
  const { t } = useTranslation("sidebar");
  const { t: tc } = useTranslation("course");
  const titleOf = useSessionTitle();
  const facts = useSpecFacts({ lead: true });
  switch (lead.kind) {
    case "station":
    case "waiting": {
      if (lead.kind === "station" || lead.status === "course") {
        const text = stationText(t, tc, lead.line);
        const look = lead.line.say !== "step" && lead.line.say !== "waits";
        const cls =
          lead.kind === "station" ? "s-lead work" : "s-lead waiting course";
        return (
          <span className={`${cls}${look ? " warn" : ""}`} title={text}>
            {text}
          </span>
        );
      }
      const text = waitText(t, lead);
      return (
        <span className={`s-lead waiting ${lead.status}`} title={text}>
          {text}
        </span>
      );
    }
    case "busy": {
      // What the child's running turn does, once the helper model said it;
      // its title while it waits for the owner.
      const working =
        lead.child.status === "working" || lead.child.status === "queued";
      const title = t("busyChild", {
        title: (working && lead.child.doing) || titleOf(lead.child),
      });
      return (
        <>
          <span title={title}>{title}</span>
          {lead.more > 0 && (
            <span className="s-more">
              {t("busyMore", { n: formatNumber(lead.more) })}
            </span>
          )}
        </>
      );
    }
    case "ended": {
      const title = t("busyChild", { title: titleOf(lead.child) });
      return <span title={title}>{title}</span>;
    }
    case "spec": {
      const text = facts(lead.spec, lead.superseded);
      return (
        <span className="s-lead recap" title={text}>
          {text}
        </span>
      );
    }
    case "live":
      return <LiveLead lead={lead} />;
    case "work": {
      const text = workText(t, lead.work);
      const title = lead.where
        ? t("workTitle", { repo: lead.where, text })
        : text;
      const warn =
        lead.work.state === "gateFailed" || lead.work.state === "deployFailed";
      return (
        <>
          <span className={`s-lead work${warn ? " warn" : ""}`} title={title}>
            {text}
          </span>
          {lead.more > 0 && (
            <span className="s-more">
              {t("moreRepos", { count: lead.more, n: formatNumber(lead.more) })}
            </span>
          )}
        </>
      );
    }
    case "noRepo":
      return <span className="s-lead quiet">{t("noRepo")}</span>;
    case "none":
      return null;
  }
}

// waitText is what the owner has to do, in words. A question is its text: the
// row stands where questions stand, a word before it would only repeat that.
function waitText(
  t: TFunction<"sidebar">,
  w: Exclude<Extract<LineTwo, { kind: "waiting" }>, { status: "course" }>,
): string {
  switch (w.status) {
    case "question":
      return w.text || t("waitsQuestionBare");
    case "plan":
      return w.text ? t("waitsPlan", { text: w.text }) : t("waitsPlanBare");
    case "approval":
      return w.text
        ? t("waitsApproval", { text: w.text })
        : t("waitsApprovalBare");
    case "reply":
      return t("waitsReply");
    case "pull": {
      const release = w.then.includes("release");
      const deploy = w.then.includes("deploy");
      const key = release
        ? deploy
          ? "waitsMergeReleaseDeploy"
          : "waitsMergeRelease"
        : deploy
          ? "waitsMergeDeploy"
          : "waitsMerge";
      return t(key, { pr: String(w.pull) });
    }
  }
}

// stationText is a station line in words: the station and step
// names and the stamps are the course area's.
function stationText(
  t: TFunction<"sidebar">,
  tc: TFunction<"course">,
  l: StationLine,
): string {
  const at = {
    station: tc(`station.${l.station}`),
    step: tc(`step.${l.step}`),
  };
  switch (l.say) {
    case "waits":
      return t("stationWaits", at);
    case "step":
      if (l.through)
        return t("stationThrough", {
          ...at,
          through: tc(`step.${l.through}`),
        });
      return l.units
        ? t("stationUnits", {
            ...at,
            done: formatNumber(l.units.done),
            total: formatNumber(l.units.total),
          })
        : t("station", at);
    default:
      return t("stationStamp", { ...at, stamp: tc(`stamp.${l.say}`) });
  }
}

// workText is a work state in words, each beginning with a capital. A pull
// request's number is never grouped: it is a name, not an amount.
function workText(t: TFunction<"sidebar">, w: Work): string {
  switch (w.state) {
    case "deployFailed":
      return w.version
        ? t("workDeployFailed", { v: w.version })
        : t("workDeployFailedBare");
    case "deploying":
      return w.version
        ? t("workDeploying", { v: w.version })
        : t("workDeployingBare");
    case "deployed":
      return w.version
        ? t("workDeployed", { v: w.version })
        : t("workDeployedBare");
    case "released":
      return w.version
        ? t("workReleased", { v: w.version })
        : t("workReleasedBare");
    case "gateFailed":
      return w.step
        ? t("workGateFailed", { step: w.step })
        : t("workGateFailedBare");
    case "merged":
      return w.pull
        ? t("workMerged", { pr: String(w.pull) })
        : t("workMergedBare");
    case "pullUnpushed":
      return t("workPullUnpushed", { pr: String(w.pull) });
    case "pullOpen":
      return t("workPullOpen", { pr: String(w.pull) });
    case "unpushed":
      return t("workUnpushed", { count: w.ahead, n: formatNumber(w.ahead) });
    case "pushed":
      return t("workPushed", { count: w.ahead, n: formatNumber(w.ahead) });
    case "clean":
      return t("workClean");
  }
}

// SessionRow is one main session, always the same height. Under its
// project's head (inProject) the project line would repeat the head: the
// title takes its place, beside the status. A spec has a sheet before its
// title. Its last line leads with the most useful fact the session has
// (lineTwo), its schedule marks at the right; one with children has a
// chevron there that folds them (open, onToggle). A row on the Done shelf
// (onShelf) is quiet and shows its time, as a built spec whose build is not
// listed does: it rests, the owner talks to its build. A spec is a main row
// only while not built or its build is not listed. The row is one button: a
// click selects the session; while the session itself is shown it folds the
// children too (foldOnClick), the chevron alone is a small target. Picking a
// row neither opens nor folds its lines: the owner goes there to read it. The
// chevron and its actions (handlers) sit beside it in the wrapper, not inside.
// In Needs you (waiting) it says how long it waits, and a pinned one carries
// its pin. Under a folded Working (oneLine) it is its title and how long it
// runs, no lines to unfold.
function SessionRow({
  row,
  open,
  onToggle,
  foldOnClick = false,
  project,
  selected,
  onSelect,
  inProject = false,
  onShelf = false,
  waiting = false,
  oneLine = false,
  fromSchedule = false,
  handlers,
  actsOpen = false,
  onOpenActs,
  onRenameAsk,
  onHover,
  onLeave,
  describedBy,
}: {
  row: Row;
  open: boolean;
  onToggle: () => void;
  foldOnClick?: boolean;
  project?: Project;
  selected: boolean;
  onSelect: (id: string) => void;
  inProject?: boolean;
  onShelf?: boolean;
  waiting?: boolean;
  oneLine?: boolean;
  // A schedule the app knows started the session: its own mark.
  fromSchedule?: boolean;
  handlers?: RowActionHandlers;
  actsOpen?: boolean;
  onOpenActs?: (id: string, open: boolean) => void;
  onRenameAsk?: (id: string) => void;
  // The recap card: armed while the pointer or the focus rests on the row.
  onHover?: (s: SessionSummary, el: HTMLElement) => void;
  onLeave?: () => void;
  describedBy?: string;
}) {
  const { t } = useTranslation("sidebar");
  const titleOf = useSessionTitle();
  const { session } = row;
  const warm = useContext(Warm);
  const enter = (el: HTMLElement) => {
    warm.enter(session, el);
    onHover?.(session, el);
  };
  const leave = () => {
    warm.leave(session.id);
    onLeave?.();
  };
  const name = project?.name ?? "";
  const rest = onShelf || specFrozen(session);
  // An open revision's unseen end counts as the build's own; its status is
  // news only where the row shows it.
  const revEnded = endedSpec(row);
  const ended = session.unseen || revEnded !== undefined;
  const unseen = ended && !rest;
  const news = session.unseen || shownEnded(row, open) !== undefined;
  const scheduled = session.scheduled === true;
  const fromSignal = session.signalId !== undefined;
  const hasKids = hasLines(row) && !oneLine;
  const busy = isBusy(session) || row.children.some(childBusy);
  // Mark done sees the open revision's unseen end too: else it holds the row
  // off the shelf. A failed mark leaves the row where it stands.
  const rowHandlers: RowActionHandlers | undefined =
    handlers && revEnded
      ? {
          ...handlers,
          onSettle: (id, on) => {
            if (on)
              markSessionSeen(revEnded.id, revEnded.lastSeq ?? 0).catch(
                () => {},
              );
            handlers.onSettle(id, on);
          },
        }
      : handlers;
  const kidsLabel = t(open ? "hideChildren" : "showChildren");
  const status = (
    <span className="s-right s-stat">
      {oneLine ? (
        <Elapsed at={turnStart(row)} />
      ) : (
        <RowStatus
          status={rowStatus(row, open)}
          unseen={news}
          at={session.lastActivityAt}
          onShelf={rest}
          ready={specReady(session)}
          since={waiting ? waitsSince(row) : undefined}
        />
      )}
    </span>
  );
  const title = (
    <span className="s-title">
      {isSpec(session) && <KindIcon kind="spec" />}
      {titleOf(session)}
    </span>
  );
  const proj = (
    <span className="s-proj">
      <ProjectBadge project={project} name={name} />
      {project && isScratch(project) ? (
        <span className="kind-pill" title={name}>
          {t("scratchKind")}
        </span>
      ) : (
        <span>{name}</span>
      )}
      {waiting && session.pinned === true && (
        <span
          className="s-pin"
          role="img"
          aria-label={t("sectionPinned")}
          title={t("sectionPinned")}
        >
          <Icon name="pin" />
        </span>
      )}
    </span>
  );
  const meta = (
    <>
      {fromSignal && (
        <span
          className="s-sched radar"
          role="img"
          aria-label={t("fromSignal")}
          title={t("fromSignal")}
        >
          <Icon name="shield" />
        </span>
      )}
      {fromSchedule && (
        <span
          className="s-sched"
          role="img"
          aria-label={t("fromSchedule")}
          title={t("fromSchedule")}
        >
          <Icon name="repeat" />
        </span>
      )}
      {scheduled && (
        <span
          className="s-sched"
          role="img"
          aria-label={t("scheduled")}
          title={t("scheduled")}
        >
          <Icon name="clock" />
        </span>
      )}
    </>
  );
  return (
    <div
      className={
        "srow-wrap" +
        (hasKids ? " has-kids" : "") +
        (selected ? " is-current" : "") +
        (handlers ? " has-acts" : "") +
        (actsOpen ? " acts-open" : "")
      }
      data-session={session.id}
    >
      <button
        className={
          "srow" +
          (unseen ? " unseen" : "") +
          (inProject ? " in-proj" : "") +
          (oneLine ? " one-line" : "") +
          (onShelf ? " settled" : "")
        }
        type="button"
        aria-current={selected ? "true" : undefined}
        aria-description={unseen ? t("unseen") : undefined}
        aria-describedby={describedBy}
        onClick={() => {
          onSelect(session.id);
          if (hasKids && foldOnClick) onToggle();
        }}
        onPointerDown={() => warm.press(session)}
        // A finger that began to scroll: no click, and no mouse leaves.
        onPointerCancel={leave}
        onMouseEnter={(e) => enter(e.currentTarget)}
        onFocus={(e) => {
          if (keyFocus(e.currentTarget)) enter(e.currentTarget);
        }}
        onMouseLeave={leave}
        onBlur={leave}
      >
        {oneLine ? (
          <>
            <ProjectBadge project={project} name={name} />
            {title}
            {status}
          </>
        ) : inProject ? (
          <>
            {title}
            {status}
          </>
        ) : (
          <>
            {proj}
            {status}
            {title}
          </>
        )}
        {!oneLine && (
          <span className="s-branch">
            <LineLead lead={lineTwo(row, open)} />
            {(fromSignal || fromSchedule || scheduled) && (
              <span className="s-marks">{meta}</span>
            )}
          </span>
        )}
      </button>
      {hasKids && (
        <button
          type="button"
          className="kids-btn"
          aria-expanded={open}
          aria-label={kidsLabel}
          title={kidsLabel}
          onClick={onToggle}
        >
          <Chevron open={open} />
        </button>
      )}
      {rowHandlers && (
        <RowMenu
          session={session}
          busy={busy}
          handlers={rowHandlers}
          open={actsOpen}
          onOpen={(o) => onOpenActs?.(session.id, o)}
          onRename={() => onRenameAsk?.(session.id)}
        />
      )}
    </div>
  );
}

// UnitRow is the line of a unit its build ran as a subagent: a started
// session's line (ChildRow) for what is no session. It works or failed; a
// done one rests with what it left. Picking it shows the build at the unit's
// call (onSelect).
function UnitRow({
  unit,
  live,
  selected,
  onShelf,
  onSelect,
}: {
  unit: CourseUnit;
  // Its build works or waits: only then a unit still runs. A turn that broke
  // off leaves the course's unit running, with nobody behind it.
  live: boolean;
  selected: boolean;
  onShelf: boolean;
  onSelect: () => void;
}) {
  const { t } = useTranslation("sidebar");
  const rest = unit.state === "done" || (unit.state === "running" && !live);
  const files =
    unit.files === undefined
      ? undefined
      : t("unitFiles", { count: unit.files, n: formatNumber(unit.files) });
  // As the rows' times read ("5m"); under a minute in seconds, never "0m".
  const time =
    unit.ms === undefined
      ? undefined
      : unit.ms < 60_000
        ? formatTimeSpan(unit.ms)
        : formatDuration(unit.ms);
  const left =
    files !== undefined && time !== undefined
      ? t("unitDone", { files, time })
      : (files ?? time);
  const status = unit.state === "failed" ? "failed" : "working";
  return (
    <div
      className={"srow-wrap child" + (selected ? " is-current" : "")}
      data-unit={unit.id}
    >
      <button
        className={"srow" + (onShelf ? " settled" : "")}
        type="button"
        aria-current={selected ? "true" : undefined}
        onClick={onSelect}
      >
        <span className={rest ? "s-title quiet" : "s-title"}>
          <KindIcon kind="build" />
          {unit.title || t("unitUntitled")}
        </span>
        <span className="s-right">
          {rest ? (
            left !== undefined && <span className="s-time">{left}</span>
          ) : (
            <span className={`status ${statusClass(status)}`}>
              {t(statusKey(status))}
            </span>
          )}
        </span>
      </button>
    </div>
  );
}

// ChildRow is one line under its main session's row, which holds everything
// else. A started session that waits for the owner reads as working here:
// the main session asks; whether the owner has seen it counts for nothing.
// One ended for good rests, quiet, until its main session is archived.
// Before its title an icon says what it does, under every kind of main
// session: a hammer builds, a lens checks (a review session).
// A build's spec (spec) has a sheet and its plan's facts for
// a title (the build's title is its own); a built one rests, quiet, no
// status; a revision being written shows its own status, the owner answers
// it there, and has the one action Archive (handlers): it goes alone, the
// build takes one open revision at a time.
function ChildRow({
  session,
  selected,
  onShelf,
  onSelect,
  superseded = false,
  handlers,
  actsOpen = false,
  onOpenActs,
}: {
  session: SessionSummary;
  selected: boolean;
  onShelf: boolean;
  onSelect: (id: string) => void;
  superseded?: boolean;
  handlers?: RowActionHandlers;
  actsOpen?: boolean;
  onOpenActs?: (id: string, open: boolean) => void;
}) {
  const { t } = useTranslation("sidebar");
  const titleOf = useSessionTitle();
  const facts = useSpecFacts({ lead: true });
  const warm = useContext(Warm);
  const spec = isSpec(session);
  const rest = spec && specFrozen(session);
  const acts = spec && !rest ? handlers : undefined;
  // A failed one keeps its word, ended or not.
  const ended = !!session.endedAt && session.status !== "failed";
  return (
    <div
      className={
        "srow-wrap child" +
        (selected ? " is-current" : "") +
        (acts ? " has-acts" : "") +
        (acts && actsOpen ? " acts-open" : "")
      }
      data-session={session.id}
    >
      <button
        className={
          "srow" +
          (onShelf ? " settled" : "") +
          (spec && session.unseen && !rest && !onShelf ? " unseen" : "")
        }
        type="button"
        aria-current={selected ? "true" : undefined}
        onClick={() => onSelect(session.id)}
        onPointerDown={() => warm.press(session)}
        onPointerCancel={() => warm.leave(session.id)}
        onMouseEnter={(e) => warm.enter(session, e.currentTarget)}
        onFocus={(e) => {
          if (keyFocus(e.currentTarget)) warm.enter(session, e.currentTarget);
        }}
        onMouseLeave={() => warm.leave(session.id)}
        onBlur={() => warm.leave(session.id)}
      >
        <span className={rest || ended ? "s-title quiet" : "s-title"}>
          {spec ? (
            <>
              <KindIcon kind="spec" />
              {facts(session, superseded)}
            </>
          ) : (
            <>
              <KindIcon kind={session.reviewRole ? "review" : "build"} />
              {titleOf(session)}
            </>
          )}
        </span>
        {ended && (
          <span className="s-right">
            <span className="s-time">
              {t("childEnded")} · <RelativeTime at={session.lastActivityAt} />
            </span>
          </span>
        )}
        {!rest && !ended && (
          <span className={acts ? "s-right s-stat" : "s-right"}>
            <RowStatus
              status={
                !spec && sectionOf(session) === "needs"
                  ? "working"
                  : shownStatus(session)
              }
              unseen={spec && session.unseen}
              at={session.lastActivityAt}
              onShelf={onShelf}
            />
          </span>
        )}
      </button>
      {acts && (
        <RowMenu
          session={session}
          busy={isBusy(session)}
          handlers={acts}
          open={actsOpen}
          onOpen={(o) => onOpenActs?.(session.id, o)}
          onRename={() => {}}
          archiveOnly
        />
      )}
    </div>
  );
}

// RowGroup is a main session's row (main) and, rolled open below it, its
// children's lines. On the Done shelf it is open while the group's own state
// unfolded it, folded whenever it comes there, or one of its children is
// selected; folding it then leaves that child (onLeave). Elsewhere it is the
// sidebar's (open, onToggle). Picking the main row leaves the group as it
// shows (keep): the lines a selected child holds open stay. A build's specs come first, its superseded ones
// folded behind a line above them unless selected, then the sessions it
// started and the units it ran as subagents (startedLines). Every part stands
// oldest first: a new line comes in below and moves none.
function RowGroup({
  row,
  onShelf,
  open,
  onToggle,
  onKeep,
  onLeave,
  selectedId,
  unitId,
  onSelect,
  onUnit,
  main,
  handlers,
  actsFor,
  onOpenActs,
}: {
  row: Row;
  onShelf: boolean;
  open: boolean;
  onToggle: () => void;
  // Off the shelf: keeps the lines open that the selection held open.
  onKeep: () => void;
  onLeave: () => void;
  selectedId?: string;
  // The unit shown of the selected main session, when one is.
  unitId?: string;
  onSelect: (id: string) => void;
  onUnit: (sessionId: string, unitId: string) => void;
  main: (open: boolean, onToggle: () => void, keep: () => void) => ReactNode;
  // The row actions, for the children that have any (ChildRow).
  handlers?: RowActionHandlers;
  actsFor?: string | null;
  onOpenActs?: (id: string, open: boolean) => void;
}) {
  const { t } = useTranslation("sidebar");
  const [shelfOpen, setShelfOpen] = useState(false);
  const reading = row.children.some((c) => c.id === selectedId);
  const shown = hasLines(row) && (onShelf ? shelfOpen || reading : open);
  const shelfToggle = () => {
    if (reading) onLeave();
    setShelfOpen(!shelfOpen && !reading);
  };
  const shelfKeep = () => {
    if (reading) setShelfOpen(true);
  };
  const current = currentSpecId(row.session, row.children);
  const [older, setOlder] = useState(false);
  const isOlder = (c: SessionSummary) => specFrozen(c) && c.id !== current;
  const specs = row.children.filter(isSpec);
  const hiddenCount = specs.filter(
    (c) => isOlder(c) && c.id !== selectedId,
  ).length;
  const shownSpecs = older
    ? specs
    : specs.filter((c) => !isOlder(c) || c.id === selectedId);
  const child = (c: SessionSummary) => (
    <ChildRow
      key={c.id}
      session={c}
      selected={c.id === selectedId}
      onShelf={onShelf}
      onSelect={onSelect}
      superseded={isOlder(c)}
      handlers={handlers}
      actsOpen={actsFor === c.id}
      onOpenActs={onOpenActs}
    />
  );
  const mine = row.session.id === selectedId ? unitId : undefined;
  return (
    <>
      {onShelf
        ? main(shown, shelfToggle, shelfKeep)
        : main(shown, onToggle, onKeep)}
      <Roll open={shown} className="kids-roll">
        {() => (
          <>
            {hiddenCount > 0 && (
              <button
                type="button"
                className="sb-more kid"
                aria-expanded={older}
                onClick={() => setOlder(!older)}
              >
                {older
                  ? t("hideOlderSpecs")
                  : t("olderSpecs", {
                      count: hiddenCount,
                      n: formatNumber(hiddenCount),
                    })}
              </button>
            )}
            {shownSpecs.map(child)}
            {startedLines(row).map((l) =>
              l.kind === "session" ? (
                child(l.session)
              ) : (
                <UnitRow
                  key={l.unit.id}
                  unit={l.unit}
                  live={isBusy(row.session)}
                  selected={l.unit.id === mine}
                  onShelf={onShelf}
                  onSelect={() => onUnit(row.session.id, l.unit.id)}
                />
              ),
            )}
          </>
        )}
      </Roll>
    </>
  );
}

// AddButton is the "+" that starts a new session in one project.
function AddButton({
  project,
  onAdd,
}: {
  project: Project;
  onAdd: (projectId: string) => void;
}) {
  const { t } = useTranslation("sidebar");
  const label = t("newSessionIn", { project: project.name });
  return (
    <button
      type="button"
      className="icon-btn sb-add"
      aria-label={label}
      title={label}
      onClick={() => onAdd(project.id)}
    >
      <Icon name="plus" />
    </button>
  );
}

// Chevron is a fold button's mark, turned down while open.
function Chevron({ open }: { open: boolean }) {
  return <Icon name="chevRight" className={open ? "chev open" : "chev"} />;
}

// FoldHeading is a section's heading as its fold button: chevron, label,
// count.
function FoldHeading({
  label,
  count,
  open,
  onToggle,
  hint,
}: {
  label: string;
  count: number;
  open: boolean;
  onToggle: () => void;
  // What stands beside the button.
  hint?: ReactNode;
}) {
  return (
    <h2 className="sb-section-h is-fold">
      <button
        type="button"
        className="fold-btn"
        aria-expanded={open}
        onClick={onToggle}
      >
        <Chevron open={open} />
        <span>{label}</span>
        <span className="n">{formatNumber(count)}</span>
      </button>
      {hint}
    </h2>
  );
}

// FoldedHint is what a folded project head hides, the most urgent kind
// only: rows that need the owner, else unseen ones, else working ones (they
// need nothing from the owner, as Working's place last says).
function FoldedHint({ rows }: { rows: readonly Row[] }) {
  const { t } = useTranslation("sidebar");
  const count = (id: SectionId) =>
    rows.filter((r) => rowSection(r) === id).length;
  const kinds = [
    ["needs", "st-approval", "foldedNeeds"],
    ["done", "st-unseen", "foldedUnseen"],
    ["working", "st-working", "foldedWorking"],
  ] as const;
  for (const [id, cls, key] of kinds) {
    const n = count(id);
    if (n === 0) continue;
    const words = t(key, { count: n, n: formatNumber(n) });
    return <HeadCount n={n} cls={cls} words={words} />;
  }
  return null;
}

// HeadCount is a number beside a folded heading, said in words.
function HeadCount({
  n,
  cls,
  words,
}: {
  n: number;
  cls: string;
  words: string;
}) {
  return (
    <span className={`status ${cls} head-urg`} title={words}>
      <span aria-hidden="true">{formatNumber(n)}</span>
      <span className="sr">{words}</span>
    </span>
  );
}

// ProjectHead is a project with sessions in the "By project" grouping: a
// fold button with the badge, name and session count, then (folded) what
// it hides and the "+". Without a project it is the head
// of the sessions of unknown projects.
function ProjectHead({
  project,
  rows,
  open,
  onToggle,
  onAdd,
}: {
  project?: Project;
  rows: readonly Row[];
  open: boolean;
  onToggle: () => void;
  onAdd?: (projectId: string) => void;
}) {
  const { t } = useTranslation("sidebar");
  const count = rows.length;
  // The heading holds the fold button only; the "+" sits beside it, not
  // inside.
  return (
    <div className="sb-proj-head">
      <h2 className="sb-section-h sb-proj-h is-fold">
        <button
          type="button"
          className="fold-btn"
          aria-expanded={open}
          onClick={onToggle}
        >
          <Chevron open={open} />
          {project && <ProjectBadge project={project} />}
          {project && isScratch(project) ? (
            <span className="nm kind-pill" title={project.name}>
              {t("scratchKind")}
            </span>
          ) : (
            <span className="nm">{project?.name ?? t("otherProjects")}</span>
          )}
          <span
            className="n"
            title={t("sessionCount", { count, n: formatNumber(count) })}
          >
            {formatNumber(count)}
          </span>
        </button>
      </h2>
      {!open && <FoldedHint rows={rows} />}
      {project && onAdd && <AddButton project={project} onAdd={onAdd} />}
    </div>
  );
}

// IdleProjects is the projects without open sessions (none, or all set
// aside; pinned ones count as open), one line each after the sections, most
// recently used first: a project a day old and forty never used stay a short,
// calm list under the work that runs. It shows the first QUIET_LIMIT until
// expanded, and folds like a project head. Each line is a button that starts
// a session in it; no "+" per line, a column of them reads restless.
function IdleProjects({
  projects,
  open,
  onToggle,
  expanded,
  onExpand,
  onAdd,
}: {
  projects: Project[];
  open: boolean;
  onToggle: () => void;
  expanded: boolean;
  onExpand: () => void;
  onAdd?: (projectId: string) => void;
}) {
  const { t } = useTranslation("sidebar");
  const hidden = Math.max(0, projects.length - QUIET_LIMIT);
  const shown = expanded ? projects : projects.slice(0, QUIET_LIMIT);
  return (
    <section className="sb-section sb-idle" aria-label={t("noSessionsYet")}>
      <FoldHeading
        label={t("noSessionsYet")}
        count={projects.length}
        open={open}
        onToggle={onToggle}
      />
      <Roll open={open}>
        {() => (
          <>
            <ul className="sb-plist">
              {shown.map((p) => (
                <li key={p.id}>
                  {onAdd ? (
                    <button
                      type="button"
                      className="sb-prow"
                      aria-label={t("newSessionIn", { project: p.name })}
                      title={t("newSessionIn", { project: p.name })}
                      onClick={() => onAdd(p.id)}
                    >
                      <ProjectBadge project={p} />
                      <span className="nm">{p.name}</span>
                    </button>
                  ) : (
                    <div className="sb-prow">
                      <ProjectBadge project={p} />
                      <span className="nm">{p.name}</span>
                    </div>
                  )}
                </li>
              ))}
            </ul>
            {hidden > 0 && (
              <button
                type="button"
                className="sb-more"
                aria-expanded={expanded}
                onClick={onExpand}
              >
                {expanded
                  ? t("showLess")
                  : t("showMore", { count: hidden, n: formatNumber(hidden) })}
              </button>
            )}
          </>
        )}
      </Roll>
    </section>
  );
}

// GroupingSwitch is the "By status" / "By project" radio group, two icons
// in the top bar; Left, Right, Up and Down move between the two as in any
// radio group.
function GroupingSwitch({
  grouping,
  onChange,
}: {
  grouping: SidebarGrouping;
  onChange: (g: SidebarGrouping) => void;
}) {
  const { t } = useTranslation("sidebar");
  const options: [SidebarGrouping, string, IconName][] = [
    ["status", t("groupByStatus"), "list"],
    ["project", t("groupByProject"), "folder"],
  ];
  const onKeyDown = (e: ReactKeyboardEvent<HTMLSpanElement>) => {
    if (!["ArrowLeft", "ArrowRight", "ArrowUp", "ArrowDown"].includes(e.key))
      return;
    e.preventDefault();
    const next = grouping === "status" ? "project" : "status";
    onChange(next);
    e.currentTarget
      .querySelector<HTMLElement>(`[data-grouping="${next}"]`)
      ?.focus();
  };
  return (
    <span
      className="seg seg-icons"
      role="radiogroup"
      aria-label={t("groupLabel")}
      onKeyDown={onKeyDown}
    >
      {options.map(([g, label, icon]) => (
        <button
          key={g}
          type="button"
          role="radio"
          data-grouping={g}
          aria-checked={grouping === g}
          aria-label={label}
          title={label}
          tabIndex={grouping === g ? 0 : -1}
          onClick={() => onChange(g)}
        >
          <Icon name={icon} />
        </button>
      ))}
    </span>
  );
}

// RailList is the collapsed sidebar's main sessions: the project badge with a
// dot for any row that shows its status word (not showsTime), in the status
// order. A tile stands for its children too: it is current while one of them
// is selected, its dot is the group's status.
function RailList({
  sessions,
  projects,
  selectedId,
  hold,
  onSelect,
  card,
}: {
  sessions: SessionSummary[];
  projects: Map<string, Project>;
  selectedId?: string;
  // Where the selected row stands by status while it stays selected.
  hold?: Hold;
  onSelect: (id: string) => void;
  // The recap card, in place of a native title: the project and title, and
  // the recap when there is one.
  card: ReturnType<typeof useRecapCard>;
}) {
  const { t } = useTranslation("sidebar");
  const titleOf = useSessionTitle();
  const warm = useContext(Warm);
  // The selected session shows when it is on the shelf too, after the others.
  const ordered = orderRows(sessions, hold);
  const onShelf = shelved(sessions);
  const holds = (r: Row) =>
    r.session.id === selectedId || r.children.some((c) => c.id === selectedId);
  const picked = nest(sessions).find((r) => holds(r) && onShelf(r.session));
  const list = picked ? [...ordered, picked] : ordered;
  return (
    <nav className="rail-col rail-list" aria-label={t("railLabel")}>
      {list.map((r) => {
        const s = r.session;
        const name = projects.get(s.projectId)?.name ?? "";
        const status = rowStatus(r);
        const idle = showsTime({
          status,
          unseen: s.unseen || shownEnded(r) !== undefined,
        });
        const enter = (el: HTMLElement) => {
          warm.enter(s, el);
          card.show(s, el, name);
        };
        const leave = () => {
          warm.leave(s.id);
          card.hide();
        };
        return (
          <button
            key={s.id}
            type="button"
            className="rail-sess"
            aria-current={holds(r) ? "true" : undefined}
            aria-label={
              idle
                ? t("railSession", { project: name, title: titleOf(s) })
                : t("railSessionStatus", {
                    project: name,
                    title: titleOf(s),
                    status: t(statusKey(status)),
                  })
            }
            aria-describedby={card.describedBy(s.id)}
            onClick={() => onSelect(s.id)}
            onPointerDown={() => warm.press(s)}
            onPointerCancel={leave}
            onMouseEnter={(e) => enter(e.currentTarget)}
            onFocus={(e) => {
              if (keyFocus(e.currentTarget)) enter(e.currentTarget);
            }}
            onMouseLeave={leave}
            onBlur={leave}
          >
            <ProjectBadge project={projects.get(s.projectId)} name={name} />
            {!idle && (
              <span
                className={`rail-dot ${statusClass(status)}`}
                aria-hidden="true"
              />
            )}
          </button>
        );
      })}
    </nav>
  );
}

// A main session's key in the folds: its children's lines.
const CHILDREN = "children:";
const childrenKey = (id: string) => CHILDREN + id;
const isChildrenKey = (key: string) => key.startsWith(CHILDREN);

const noSessions: readonly SessionSummary[] = [];
const noSchedules: readonly Schedule[] = [];
const noSignals: readonly Signal[] = [];
const noAlerts: readonly string[] = [];

// Rows of a fold rolling up are inert: no focus target for the refocus after
// a row action.
const focusable = (el: HTMLElement) => el.closest(".roll[inert]") === null;

// Sidebar: the wordmark with the search and collapse buttons, New session,
// the grouping and the sessions in their sections; the account at the foot.
// Collapsed (rail) it is a column of icons. On narrow screens it is a drawer
// (drawerOpen), a modal dialog while open. Cmd+K or Ctrl+K opens the search
// from anywhere.
function SidebarBody({
  sessions,
  hidden = noSessions,
  projects,
  selectedId,
  unitId,
  onSelect,
  onUnit,
  unfoldId,
  onUnfolded,
  onNewSession,
  onNewScratch,
  newSessionOpen = false,
  loaded,
  error,
  grouping = "status",
  onGrouping,
  rail = false,
  onRail,
  narrow = false,
  drawerOpen = false,
  onCloseDrawer,
  onOpenSettings,
  onOpenProjects,
  onOpenArchived,
  schedules = noSchedules,
  onOpenSchedules,
  schedulesOpen = false,
  signals = noSignals,
  onOpenSignals,
  signalsOpen = false,
  onOpenLogs,
  onOpenUsage,
  onOpenSystem,
  projectsOpen = false,
  settingsOpen = false,
  usageOpen = false,
  systemOpen = false,
  logsOpen = false,
  settingsAlerts = noAlerts,
  projectsError = null,
  asks = 0,
  onOpenAsks,
  onPin,
  onSettle,
  onRename,
  onArchive,
}: {
  sessions: SessionSummary[];
  // The sessions out of the list while their archive can be undone.
  hidden?: readonly SessionSummary[];
  projects: Project[];
  selectedId?: string;
  onSelect: (id: string) => void;
  // A unit a build ran as a subagent has a line and no session: picking it
  // shows the build at the unit's call (onUnit, with the build's id and the
  // unit's); unitId is the one shown of the selected session. Without onUnit
  // the line shows the build.
  unitId?: string;
  onUnit?: (sessionId: string, unitId: string) => void;
  // A main session whose lines unfold once it is listed: a build just
  // started from a spec.
  unfoldId?: string;
  // The unfold asked for happened: the asker forgets it.
  onUnfolded?: () => void;
  // projectId: the project to start in (a project's "+"); without one the
  // new session's own default.
  onNewSession?: (projectId?: string) => void;
  // Makes an empty project and opens New session in it.
  onNewScratch?: () => Promise<void>;
  // Projects and Settings: items in the account menu (Projects an icon in
  // the rail, Settings its avatar); projectsOpen and settingsOpen mark them
  // as the view shown.
  onOpenProjects?: () => void;
  projectsOpen?: boolean;
  settingsOpen?: boolean;
  // The archived sessions' page: the list's last entry (not in the rail).
  // From the search: the query as the page's filter, at the chosen session.
  onOpenArchived?: (target?: { query: string; id?: string }) => void;
  // The schedules page: the entry above Archived (not in the rail), with
  // the number of schedule runs to look at; schedulesOpen marks it as the
  // view shown. schedules: the ones known, whose sessions carry their mark.
  schedules?: readonly Schedule[];
  onOpenSchedules?: () => void;
  schedulesOpen?: boolean;
  // The signals page: the entry between Schedules and Archived, with the
  // number of signals to look at; signalsOpen marks it as the view shown.
  // signals: the ones known, the counter's source.
  signals?: readonly Signal[];
  onOpenSignals?: () => void;
  signalsOpen?: boolean;
  // The usage page: an item in the account menu (an icon in the rail);
  // usageOpen marks it as the view shown.
  onOpenUsage?: () => void;
  usageOpen?: boolean;
  // The system page: the same, next to Usage.
  onOpenSystem?: () => void;
  systemOpen?: boolean;
  // The server's log page: an item in the account menu (an icon in the
  // rail); logsOpen marks it as the view shown.
  onOpenLogs?: () => void;
  logsOpen?: boolean;
  // Why Settings needs a look (translated, e.g. the sandbox needs a
  // rebuild): one dot on Settings (account menu, avatar, the rail's avatar)
  // that names them all. Empty: no dot.
  settingsAlerts?: readonly string[];
  // The project list failed to load: an empty list is not "no projects".
  projectsError?: ErrorCode | null;
  // newSessionOpen marks New session as the view shown.
  newSessionOpen?: boolean;
  loaded: boolean;
  error: ErrorCode | null;
  grouping?: SidebarGrouping;
  onGrouping?: (g: SidebarGrouping) => void;
  // rail: collapsed to the icon column (wide screens only).
  rail?: boolean;
  onRail?: (rail: boolean) => void;
  narrow?: boolean;
  drawerOpen?: boolean;
  onCloseDrawer?: () => void;
  onOpenSettings?: () => void;
  // asks: the open network questions. By status they count in Needs you and
  // stand as one line at its top, which calls onOpenAsks (their banner).
  asks?: number;
  onOpenAsks?: () => void;
  // A row's actions (all four, or none).
  onPin?: (id: string, pinned: boolean) => void;
  onSettle?: (id: string, settled: boolean) => void;
  onRename?: (id: string, title: string) => void;
  onArchive?: (id: string) => void;
}) {
  const { t } = useTranslation("sidebar");
  const [searching, setSearching] = useState(false);
  // New session opens the project launcher; without any project there is
  // nothing to pick, it starts right away (the new session says why).
  const [launching, setLaunching, launchWrap] = usePopup();
  // The search palette takes over from the launcher.
  const openSearch = () => {
    setLaunching(false);
    setSearching(true);
  };
  // The drawer closing takes the launcher with it.
  const [drawerWas, setDrawerWas] = useState(drawerOpen);
  if (drawerOpen !== drawerWas) {
    setDrawerWas(drawerOpen);
    if (!drawerOpen) setLaunching(false);
  }
  const folds = useFolds();
  // A group on the Done shelf is folded when it comes back from there: its
  // stored fold goes, and that of a session neither listed nor hidden. Only
  // on a loaded list: stream frames land before the first load answers, a
  // list of those alone would forget every other fold.
  const { keys: foldKeys, forget, unfold } = folds;
  // Only once the session is listed: the clean-up below forgets the fold of
  // one that is not.
  const unfoldListed =
    unfoldId !== undefined && sessions.some((s) => s.id === unfoldId);
  useEffect(() => {
    if (!unfoldListed || unfoldId === undefined) return;
    unfold(childrenKey(unfoldId));
    // Once: the owner's fold afterwards stands.
    onUnfolded?.();
  }, [unfoldListed, unfoldId, unfold, onUnfolded]);
  useEffect(() => {
    if (!loaded || error) return;
    const all = [...sessions, ...hidden];
    if (all.length === 0) return;
    const onShelf = shelved(all);
    const kept = new Set(
      all.filter((s) => !onShelf(s)).map((s) => childrenKey(s.id)),
    );
    const stale = foldKeys.filter((k) => isChildrenKey(k) && !kept.has(k));
    if (stale.length > 0) forget(stale);
  }, [loaded, error, sessions, hidden, foldKeys, forget]);
  const used = useMemo(() => lastUse(sessions), [sessions]);
  // The selected row keeps its place while it stays selected.
  const holds = useHold(sessions, projects, selectedId);
  // The cut lists the owner expanded, keyed like the folds; not kept.
  const [more, setMore] = useState<Record<string, boolean>>({});
  // The row whose actions menu is open, the one whose title is asked for.
  const [actsFor, setActsFor] = useState<string | null>(null);
  const [renameFor, setRenameFor] = useState<string | null>(null);
  const projectOf = new Map(projects.map((p) => [p.id, p]));
  const compact = rail && !narrow;
  const modal = narrow && drawerOpen;
  const aside = useRef<HTMLElement>(null);
  // Touch screens and the narrow drawer have no hover: no card.
  const card = useRecapCard(
    useMediaQuery("(hover: hover)") && !narrow,
    sessions,
  );

  // Capture phase on window: the terminal and the composer must not swallow
  // the shortcut before it gets here.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (!isSearchShortcut(e)) return;
      e.preventDefault();
      e.stopPropagation();
      // A held key repeats keydown: only the first press toggles.
      if (e.repeat) return;
      setLaunching(false);
      setSearching((s) => !s);
    };
    window.addEventListener("keydown", onKey, true);
    return () => window.removeEventListener("keydown", onKey, true);
  }, [setLaunching]);

  // The drawer takes focus when it opens.
  useEffect(() => {
    if (modal && aside.current) focusables(aside.current)[0]?.focus();
  }, [modal]);

  // As a dialog: Escape closes it, Tab stays inside. Keys from the search
  // palette (a portal, outside this element) are not the drawer's.
  const onKeyDown = (e: ReactKeyboardEvent<HTMLElement>) => {
    if (!modal || !aside.current?.contains(e.target as Node)) return;
    if (e.key === "Escape") {
      e.preventDefault();
      onCloseDrawer?.();
      return;
    }
    if (e.key === "Tab") trapTab(e, aside.current);
  };

  const show = (id: string) => {
    card.hide();
    onSelect(id);
  };
  const select = (id: string) => {
    show(id);
    if (narrow) onCloseDrawer?.();
  };
  // selectUnit shows a build at the unit it ran as a subagent.
  const selectUnit = (sessionId: string, unit: string) => {
    card.hide();
    if (onUnit) onUnit(sessionId, unit);
    else onSelect(sessionId);
    if (narrow) onCloseDrawer?.();
  };
  // unitShown: the selected session is this row's, shown at one of its units;
  // that unit's line is the current one, not the row.
  const unitShown = (row: Row) =>
    unitId !== undefined &&
    row.session.id === selectedId &&
    subagentUnits(row.session).some((u) => u.id === unitId);
  // leaveChild shows the main session while one of its children is
  // selected: the group folds, or goes to the shelf. The drawer stays open.
  const leaveChild = (id: string) => {
    const row = nest(sessions).find((r) => r.session.id === id);
    if (row?.children.some((c) => c.id === selectedId)) show(id);
  };
  const startNew = onNewSession
    ? (projectId?: string) => {
        onNewSession(projectId);
        if (narrow) onCloseDrawer?.();
      }
    : undefined;
  const newScratch =
    onNewScratch &&
    (() => {
      setLaunching(false);
      if (narrow) onCloseDrawer?.();
      void onNewScratch();
    });
  const launchButton = useRef<HTMLButtonElement>(null);
  const canLaunch = startNew !== undefined && projects.length > 0;
  const onNewClick = () => (canLaunch ? setLaunching((o) => !o) : startNew?.());
  const launcher = (className: string) =>
    launching &&
    canLaunch && (
      <ProjectLauncher
        className={className}
        projects={projects}
        used={used}
        initialProjectId={sessions.find((s) => s.id === selectedId)?.projectId}
        sessions={sessions}
        onPick={(id) => {
          setLaunching(false);
          startNew(id);
        }}
        onScratch={newScratch}
        onClose={() => {
          setLaunching(false);
          launchButton.current?.focus();
        }}
      />
    );
  const openArchived = onOpenArchived
    ? (target?: { query: string; id?: string }) => {
        onOpenArchived(target);
        if (narrow) onCloseDrawer?.();
      }
    : undefined;
  const openSchedules = onOpenSchedules
    ? () => {
        onOpenSchedules();
        if (narrow) onCloseDrawer?.();
      }
    : undefined;
  const openSignals = onOpenSignals
    ? () => {
        onOpenSignals();
        if (narrow) onCloseDrawer?.();
      }
    : undefined;
  // The drawer closes first: its focus return must not take the focus back
  // from the banner.
  const openAsks = () => {
    if (narrow) onCloseDrawer?.();
    onOpenAsks?.();
  };
  const attention = scheduleAttention(schedules, sessions);
  const signalAttn = signalAttention(signals);
  const openLogs = onOpenLogs
    ? () => {
        onOpenLogs();
        if (narrow) onCloseDrawer?.();
      }
    : undefined;
  const openUsage = onOpenUsage
    ? () => {
        onOpenUsage();
        if (narrow) onCloseDrawer?.();
      }
    : undefined;
  const openSystem = onOpenSystem
    ? () => {
        onOpenSystem();
        if (narrow) onCloseDrawer?.();
      }
    : undefined;
  const openProjects = onOpenProjects
    ? () => {
        onOpenProjects();
        if (narrow) onCloseDrawer?.();
      }
    : undefined;
  const settings = onOpenSettings
    ? () => {
        onOpenSettings();
        if (narrow) onCloseDrawer?.();
      }
    : undefined;

  const collapse = (
    <button
      type="button"
      className="icon-btn collapse-btn"
      aria-label={
        narrow ? t("closeSidebar") : compact ? t("expand") : t("collapse")
      }
      aria-pressed={narrow ? undefined : compact}
      aria-controls={narrow ? undefined : SIDEBAR_ID}
      title={narrow ? t("closeSidebar") : compact ? t("expand") : t("collapse")}
      onClick={() => (narrow ? onCloseDrawer?.() : onRail?.(!compact))}
    >
      <Icon name="sidebar" />
    </button>
  );

  // After a row's action its button may be gone (the row moved or left):
  // focus goes to the toast's Undo, the next sensible stop; without one, or
  // in the open drawer (a modal: the toast is outside it), to the row button
  // nearest to where the row was.
  // refocus holds that place (the row's index and session) until the
  // render that shows the outcome. An archive checks first: while the row
  // is still there with focus in it, nothing has happened yet and it waits;
  // focus moved elsewhere meanwhile (a question, a click) drops it.
  // The row actions' notice as it reads now: a change says the action's
  // outcome arrived.
  const actionsNotice = () => {
    const el = document.querySelector<HTMLElement>(
      '.sb-toast[data-notice="session-actions"]',
    );
    return el === null ? null : { el, text: el.textContent };
  };
  const refocus = useRef<{
    at: number;
    id: string;
    before: { el: HTMLElement; text: string | null } | null;
  } | null>(null);
  const rowButtons = () =>
    [
      ...(aside.current?.querySelectorAll<HTMLElement>(
        "nav.sb-list .srow-wrap > .srow",
      ) ?? []),
    ].filter(focusable);
  const acted = (id: string) => {
    const at = rowButtons().findIndex(
      (b) => (b.parentElement as HTMLElement).dataset.session === id,
    );
    refocus.current = { at: Math.max(0, at), id, before: actionsNotice() };
  };
  useEffect(() => {
    if (refocus.current === null) return;
    const { at, id, before } = refocus.current;
    const row = rowButtons().find(
      (b) => (b.parentElement as HTMLElement).dataset.session === id,
    )?.parentElement;
    const now = actionsNotice();
    const news =
      now !== null &&
      (before === null || now.el !== before.el || now.text !== before.text);
    if (row && !news) {
      if (!row.contains(document.activeElement)) refocus.current = null;
      return;
    }
    refocus.current = null;
    const undo = modal
      ? null
      : // The row actions' own notice (the app's "session-actions" slot),
        // never another notice's button.
        document.querySelector<HTMLElement>(
          '.sb-toast[data-notice="session-actions"] .undo',
        );
    if (undo) {
      undo.focus();
      return;
    }
    const left = rowButtons();
    if (left.length > 0) left[Math.min(at, left.length - 1)].focus();
  });

  // What held the focus in the open drawer may go with its section (its last
  // row left): the focus stays in the drawer, or Escape and Tab would no
  // longer reach it.
  const focused = useRef<Element | null>(null);
  useEffect(() => {
    if (!modal || focused.current === null || focused.current.isConnected)
      return;
    focused.current = null;
    if (document.activeElement !== document.body || !aside.current) return;
    const next =
      [
        ...aside.current.querySelectorAll<HTMLElement>(
          "nav.sb-list :is(.fold-btn, .srow)",
        ),
      ].find(focusable) ?? focusables(aside.current)[0];
    next?.focus();
  });

  // A row's actions, when all four are wired.
  const handlers: RowActionHandlers | undefined =
    onPin && onSettle && onRename && onArchive
      ? {
          onRename,
          onPin: (id, on) => {
            acted(id);
            onPin(id, on);
          },
          onSettle: (id, on) => {
            acted(id);
            if (on) leaveChild(id);
            onSettle(id, on);
          },
          onArchive: (id) => {
            acted(id);
            onArchive(id);
          },
        }
      : undefined;
  const openActs = (id: string, open: boolean) =>
    setActsFor((cur) => (open ? id : cur === id ? null : cur));
  const renaming = sessions.find((x) => x.id === renameFor);
  // A session archived or gone while its title is asked for: the dialog
  // closes for good, and does not come back with it (an unarchive). Set
  // while rendering, as drawerWas: an effect would render once more.
  if (renameFor !== null && renaming === undefined) setRenameFor(null);
  // The dialog gone, the focus goes back to its row's menu button.
  const endRename = () => {
    setRenameFor(null);
    [...(aside.current?.querySelectorAll<HTMLElement>(".srow-wrap") ?? [])]
      .find((w) => w.dataset.session === renameFor)
      ?.querySelector<HTMLElement>(".row-menu-btn")
      ?.focus();
  };
  // A row: its main session, then its children's lines. The group is open
  // while the owner unfolded it or reads one of its children; folding it then
  // leaves that child. Off the shelf the unfolding is kept, on it RowGroup's.
  const rowView = (
    row: Row,
    inProject: boolean,
    onShelf = false,
    waiting = false,
  ): ReactNode => {
    const s = row.session;
    const key = childrenKey(s.id);
    const unfolded = !folds.isFolded(key, true);
    const atUnit = unitShown(row);
    const reading = atUnit || row.children.some((c) => c.id === selectedId);
    const toggle = () => {
      // Back to the main session itself: its unit's line folds away.
      if (atUnit) show(s.id);
      else if (reading) leaveChild(s.id);
      if (unfolded || !reading) folds.toggle(key, true);
    };
    return (
      <RowGroup
        key={s.id}
        row={row}
        onShelf={onShelf}
        open={unfolded || reading}
        onToggle={toggle}
        onKeep={() => {
          if (reading) unfold(key);
        }}
        onLeave={() => leaveChild(s.id)}
        selectedId={selectedId}
        unitId={unitId}
        onSelect={select}
        onUnit={selectUnit}
        main={(open, onToggle, keep) =>
          sessionRow(row, {
            open,
            onToggle,
            onPick: (id) => {
              keep();
              select(id);
            },
            inProject,
            onShelf,
            waiting,
          })
        }
        handlers={handlers}
        actsFor={actsFor}
        onOpenActs={openActs}
      />
    );
  };
  const sessionRow = (
    row: Row,
    {
      open,
      onToggle,
      onPick,
      inProject,
      onShelf,
      waiting,
    }: {
      open: boolean;
      onToggle: () => void;
      onPick: (id: string) => void;
      inProject: boolean;
      onShelf: boolean;
      waiting: boolean;
    },
  ) => {
    const s = row.session;
    return (
      <SessionRow
        key={s.id}
        row={row}
        open={open}
        onToggle={onToggle}
        // Only the session itself, shown: a click elsewhere picks it. Not in
        // the narrow drawer: picking closes it, the fold would flip unseen.
        foldOnClick={!narrow && s.id === selectedId && !unitShown(row)}
        inProject={inProject}
        onShelf={onShelf}
        waiting={waiting}
        fromSchedule={knownSchedule(schedules, s) !== undefined}
        project={projectOf.get(s.projectId)}
        // Shown at a unit, the unit's line is the current one, while it
        // shows: a folded group on the shelf leaves the row current.
        selected={s.id === selectedId && !(open && unitShown(row))}
        onSelect={onPick}
        handlers={handlers}
        actsOpen={actsFor === s.id}
        onOpenActs={openActs}
        onRenameAsk={setRenameFor}
        // The row shows the title already: a card only for a recap.
        onHover={s.recap ? card.show : undefined}
        onLeave={card.hide}
        describedBy={card.describedBy(s.id)}
      />
    );
  };

  // oneLine is the row being read under a folded Working: it is the current
  // one, shown at a session it started too.
  const oneLine = (row: Row) => {
    const s = row.session;
    return (
      <SessionRow
        key={s.id}
        row={row}
        oneLine
        open={false}
        onToggle={() => undefined}
        project={projectOf.get(s.projectId)}
        selected
        onSelect={select}
        handlers={handlers}
        actsOpen={actsFor === s.id}
        onOpenActs={openActs}
        onRenameAsk={setRenameFor}
        onHover={s.recap ? card.show : undefined}
        onLeave={card.hide}
        describedBy={card.describedBy(s.id)}
      />
    );
  };

  // rows is a list cut to its loud rows and the first quiet ones, with
  // "Show N more" below while rows are hidden, "Show less" once expanded.
  const rows = (
    key: string,
    list: readonly Row[],
    inProject = false,
    onShelf = false,
    waiting = false,
  ) => {
    const cut = cutRows(list, selectedId);
    const expanded = more[key] === true;
    const shown = expanded ? list : cut.shown;
    return (
      <>
        {shown.map((r) => rowView(r, inProject, onShelf, waiting))}
        {cut.hidden > 0 && (
          <button
            type="button"
            className="sb-more"
            aria-expanded={expanded}
            onClick={() => setMore((m) => ({ ...m, [key]: !expanded }))}
          >
            {expanded
              ? t("showLess")
              : t("showMore", {
                  count: cut.hidden,
                  n: formatNumber(cut.hidden),
                })}
          </button>
        )}
      </>
    );
  };

  // Pinned rows, above the sections in both groupings, with their project
  // line; the heading does not fold and the list is never cut (the owner
  // pinned each one to keep it in sight).
  const pinnedSection = (pinned: Row[]) =>
    pinned.length > 0 && (
      <section className="sb-section" aria-label={t("sectionPinned")}>
        <h2 className="sb-section-h">
          <span>{t("sectionPinned")}</span>
          <span className="n">{formatNumber(pinned.length)}</span>
        </h2>
        {pinned.map((r) => rowView(r, false))}
      </section>
    );

  // A foldable section: its heading (the fold button) first, then while
  // open its rows.
  const foldable = (
    key: string,
    className: string,
    label: string,
    head: ReactNode,
    body: ReactNode,
  ) => (
    <section
      className={`sb-section ${className}`.trim()}
      key={key}
      aria-label={label}
    >
      {head}
      {body}
    </section>
  );

  // Working by status, last of the sections and folded until the owner opens
  // it (key working): a working session needs nothing from the owner. Folded,
  // it shows the one being read alone, in one line: the owner must see where
  // they are. A main session that ended unseen while a child works counts in
  // the tab's title (attentionCount): folded, the heading says so.
  const workingSection = (list: Row[]) => {
    if (list.length === 0) return null;
    const open = !folds.isFolded("working", true);
    const read = list.find(
      (r) =>
        r.session.id === selectedId ||
        r.children.some((c) => c.id === selectedId),
    );
    const unseen = list.filter((r) => sectionOf(r.session) === "done").length;
    return foldable(
      "working",
      "",
      t("sectionWorking"),
      <FoldHeading
        label={t("sectionWorking")}
        count={list.length}
        open={open}
        onToggle={() => folds.toggle("working", true)}
        hint={
          !open &&
          unseen > 0 && (
            <HeadCount
              n={unseen}
              cls="st-unseen"
              words={t("foldedUnseen", {
                count: unseen,
                n: formatNumber(unseen),
              })}
            />
          )
        }
      />,
      <>
        {!open && read && oneLine(read)}
        <Roll open={open}>{() => rows("working", list)}</Roll>
      </>,
    );
  };

  // The Done shelf at the end, folded until opened.
  const settledSection = (settled: Row[]) => {
    if (settled.length === 0) return null;
    const open = !folds.isFolded("settled", true);
    return foldable(
      "settled",
      "sb-settled",
      t("sectionSettled"),
      <FoldHeading
        label={t("sectionSettled")}
        count={settled.length}
        open={open}
        onToggle={() => folds.toggle("settled", true)}
      />,
      <Roll open={open}>{() => rows("settled", settled, false, true)}</Roll>,
    );
  };

  // Without any project there is nothing to start: say so and point to the
  // projects page (unless the list failed to load; the error shows then).
  // With projects but none to show (only idle scratch projects) the same
  // links point on, under the empty text.
  const none = (text: string) => (
    <div className="sb-none">
      <p className="sb-empty">{text}</p>
      {openProjects && (
        <button type="button" className="sb-link" onClick={openProjects}>
          {t("addProject")}
        </button>
      )}
      {newScratch && (
        <button type="button" className="sb-link" onClick={newScratch}>
          {t("launcherScratch")}
        </button>
      )}
    </div>
  );
  const linked = !projectsError && !error;
  const noProjects =
    projects.length === 0 && linked ? none(t("noProjects")) : null;

  const sectionList = () => {
    if (grouping === "project") {
      const layout = holdInProject(
        layoutByProject(sessions, projects),
        holds.project,
      );
      // Idle: no session that is not set aside. A project whose open
      // sessions are all pinned keeps its head (no rows under it); a scratch
      // project is not listed here.
      const idle = byLastUse(
        layout.projects.flatMap((g) =>
          g.project && g.open === 0 && !isScratch(g.project) ? [g.project] : [],
        ),
        used,
      );
      if (
        idle.length === 0 &&
        layout.projects.every((g) => g.open === 0) &&
        layout.pinned.length === 0 &&
        layout.settled.length === 0
      )
        return (
          noProjects ??
          (error ? null : linked ? (
            none(t("empty"))
          ) : (
            <p className="sb-empty">{t("empty")}</p>
          ))
        );
      const idleOpen = !folds.isFolded("idle");
      const idleExpanded = more.idle === true;
      return (
        <>
          {pinnedSection(layout.pinned)}
          {layout.projects.map((g) => {
            if (g.open === 0) return null;
            const key = `project:${g.projectId ?? "other"}`;
            const open = !folds.isFolded(key);
            return foldable(
              key,
              "",
              g.project?.name ?? t("otherProjects"),
              <ProjectHead
                project={g.project}
                rows={g.sessions}
                open={open}
                onToggle={() => folds.toggle(key)}
                onAdd={startNew}
              />,
              <Roll open={open}>{() => rows(key, g.sessions, true)}</Roll>,
            );
          })}
          {idle.length > 0 && (
            <IdleProjects
              projects={idle}
              open={idleOpen}
              onToggle={() => folds.toggle("idle")}
              expanded={idleExpanded}
              onExpand={() => setMore((m) => ({ ...m, idle: !idleExpanded }))}
              onAdd={startNew}
            />
          )}
          {settledSection(layout.settled)}
        </>
      );
    }
    // A section without rows is not there. Without sessions the list is empty:
    // New session sits right above, and the centre says "No sessions yet" with
    // its own button.
    const layout = holdInStatus(layoutByStatus(sessions), holds.status);
    return (
      <>
        {pinnedSection(layout.pinned)}
        {SHOWN_ORDER.map((id) => {
          const key = `section:${id}`;
          const list = layout.sections[id];
          if (id === "working") return workingSection(list);
          // Open network questions count in Needs you, one each, as a line
          // of their own above its rows.
          const waiting = id === "needs" ? asks : 0;
          if (list.length === 0 && waiting === 0) return null;
          // Needs you does not fold: what waits must not be put out of sight.
          const needs = id === "needs";
          const open = needs || !folds.isFolded(key);
          return foldable(
            key,
            needs ? "sb-needs" : "",
            t(sectionKeys[id]),
            needs ? (
              <h2 className="sb-section-h">
                <span>{t(sectionKeys[id])}</span>
                <span className="n">{formatNumber(list.length + waiting)}</span>
              </h2>
            ) : (
              <FoldHeading
                label={t(sectionKeys[id])}
                count={list.length}
                open={open}
                onToggle={() => folds.toggle(key)}
              />
            ),
            <Roll open={open}>
              {() => (
                <>
                  {waiting > 0 && (
                    <button
                      type="button"
                      className="nav-row sb-asks"
                      onClick={openAsks}
                    >
                      <Icon name="shield" />
                      <span>
                        {t("asksWaiting", {
                          count: waiting,
                          n: formatNumber(waiting),
                        })}
                      </span>
                    </button>
                  )}
                  {rows(key, list, false, false, needs)}
                </>
              )}
            </Roll>,
          );
        })}
        {settledSection(layout.settled)}
      </>
    );
  };

  const searchTitle = t("searchTitle", { shortcut: t(shortcutKey()) });
  return (
    <aside
      ref={aside}
      id={SIDEBAR_ID}
      className="sidebar"
      aria-label={t("label")}
      role={modal ? "dialog" : undefined}
      aria-modal={modal ? true : undefined}
      inert={narrow && !drawerOpen}
      onKeyDown={onKeyDown}
      onFocus={(e) => {
        focused.current = e.target;
      }}
    >
      <div className="sb-top">
        <h1 className={compact ? "sr" : "wordmark"}>
          {t("appName", { ns: "common" })}
        </h1>
        {compact ? (
          collapse
        ) : (
          <span className="sb-top-btns">
            {onGrouping && (
              <GroupingSwitch grouping={grouping} onChange={onGrouping} />
            )}
            <button
              type="button"
              className="icon-btn"
              aria-label={t("search")}
              aria-haspopup="dialog"
              aria-keyshortcuts="Meta+K Control+K"
              title={searchTitle}
              onClick={openSearch}
            >
              <Icon name="search" />
            </button>
            {collapse}
          </span>
        )}
      </div>
      {compact ? (
        <>
          <div className="rail-col">
            {startNew && (
              <div className="launch-wrap" ref={launchWrap}>
                <button
                  ref={launchButton}
                  type="button"
                  className="icon-btn"
                  aria-label={t("newSession")}
                  aria-current={newSessionOpen ? "page" : undefined}
                  aria-haspopup={canLaunch ? "dialog" : undefined}
                  aria-expanded={canLaunch ? launching : undefined}
                  title={t("newSession")}
                  onClick={onNewClick}
                >
                  <Icon name="plus" />
                </button>
                {launcher("rail-launcher")}
              </div>
            )}
            <button
              type="button"
              className="icon-btn"
              aria-label={t("search")}
              aria-haspopup="dialog"
              aria-keyshortcuts="Meta+K Control+K"
              title={searchTitle}
              onClick={openSearch}
            >
              <Icon name="search" />
            </button>
          </div>
          {loaded && (
            <RailList
              sessions={sessions}
              projects={projectOf}
              selectedId={selectedId}
              hold={holds.status}
              onSelect={select}
              card={card}
            />
          )}
          <span className="rail-grow" />
          {(openProjects || openUsage || openSystem || openLogs) && (
            <div className="rail-col rail-pages">
              {openProjects && (
                <button
                  type="button"
                  className="icon-btn"
                  aria-label={t("projects")}
                  aria-current={projectsOpen ? "page" : undefined}
                  title={t("projects")}
                  onClick={openProjects}
                >
                  <Icon name="folder" />
                </button>
              )}
              {openUsage && (
                <button
                  type="button"
                  className="icon-btn"
                  aria-label={t("usage")}
                  aria-current={usageOpen ? "page" : undefined}
                  title={t("usage")}
                  onClick={openUsage}
                >
                  <Icon name="usage" />
                </button>
              )}
              {openSystem && (
                <button
                  type="button"
                  className="icon-btn"
                  aria-label={t("system")}
                  aria-current={systemOpen ? "page" : undefined}
                  title={t("system")}
                  onClick={openSystem}
                >
                  <Icon name="system" />
                </button>
              )}
              {openLogs && (
                <button
                  type="button"
                  className="icon-btn"
                  aria-label={t("log")}
                  aria-current={logsOpen ? "page" : undefined}
                  title={t("log")}
                  onClick={openLogs}
                >
                  <Icon name="list" />
                </button>
              )}
            </div>
          )}
          <UserMenu
            compact
            onOpenSettings={settings}
            settingsOpen={settingsOpen}
            settingsAlerts={settingsAlerts}
          />
        </>
      ) : (
        <>
          <div className="sb-tools" ref={launchWrap}>
            {startNew && (
              <button
                ref={launchButton}
                type="button"
                className="nav-row"
                aria-current={newSessionOpen ? "page" : undefined}
                aria-haspopup={canLaunch ? "dialog" : undefined}
                aria-expanded={canLaunch ? launching : undefined}
                onClick={onNewClick}
              >
                <span className="plus-disc" aria-hidden="true">
                  <Icon name="plus" />
                </span>
                <span>{t("newSession")}</span>
                {canLaunch && <Icon name="chevDown" className="new-chev" />}
              </button>
            )}
            {launcher("tools-launcher")}
          </div>
          <nav className="sb-list" aria-label={t("listLabel")}>
            {error && (
              <p className="sb-error" role="alert">
                {t(error, { ns: "errors" })}
              </p>
            )}
            {!loaded && <p className="sb-empty">{t("loading")}</p>}
            {loaded && sectionList()}
            {openSchedules && (
              <button
                type="button"
                className="nav-row foot"
                aria-current={schedulesOpen ? "page" : undefined}
                onClick={openSchedules}
              >
                <Icon name="clock" />
                <span>{t("schedules")}</span>{" "}
                {attention > 0 && (
                  <span className="nav-count">
                    <span aria-hidden="true">{formatNumber(attention)}</span>
                    <span className="sr">
                      {t("schedulesAttention", {
                        count: attention,
                        n: formatNumber(attention),
                      })}
                    </span>
                  </span>
                )}
              </button>
            )}
            {openSignals && (
              <button
                type="button"
                className="nav-row foot"
                aria-current={signalsOpen ? "page" : undefined}
                onClick={openSignals}
              >
                <Icon name="shield" />
                <span>{t("signals")}</span>{" "}
                {signalAttn > 0 && (
                  <span className="nav-count">
                    <span aria-hidden="true">{formatNumber(signalAttn)}</span>
                    <span className="sr">
                      {t("signalsAttention", {
                        count: signalAttn,
                        n: formatNumber(signalAttn),
                      })}
                    </span>
                  </span>
                )}
              </button>
            )}
            {openArchived && (
              <button
                type="button"
                className="nav-row foot"
                onClick={() => openArchived()}
              >
                <Icon name="archive" />
                <span>{t("archived")}</span>
              </button>
            )}
          </nav>
          <UserMenu
            onOpenProjects={openProjects}
            onOpenSettings={settings}
            onOpenUsage={openUsage}
            onOpenSystem={openSystem}
            onOpenLogs={openLogs}
            projectsOpen={projectsOpen}
            settingsOpen={settingsOpen}
            usageOpen={usageOpen}
            systemOpen={systemOpen}
            logsOpen={logsOpen}
            settingsAlerts={settingsAlerts}
          />
        </>
      )}
      {searching &&
        createPortal(
          <SearchPalette
            sessions={sessions}
            projects={projects}
            onSelect={select}
            onNewSession={startNew}
            onOpenArchived={
              openArchived &&
              ((query, id) => openArchived({ query, ...(id && { id }) }))
            }
            onClose={() => setSearching(false)}
          />,
          document.body,
        )}
      {renaming && onRename && (
        <RenameDialog
          key={renaming.id}
          title={renaming.title}
          pending={renaming.titlePending}
          onSave={(title) => onRename(renaming.id, title)}
          onClose={endRename}
        />
      )}
      {card.card}
    </aside>
  );
}

// Sidebar is the list with what opens a session heard of. onWarm: the owner is
// about to open the session (the pointer rests on what opens it, the focus
// came to it, it is pressed); onWarmCancel: they left it again after that.
export function Sidebar({
  onWarm,
  onWarmCancel,
  ...body
}: Parameters<typeof SidebarBody>[0] & {
  onWarm?: (s: SessionSummary) => void;
  onWarmCancel?: (sessionId: string) => void;
}) {
  return (
    <Warm.Provider value={useWarmer(onWarm, onWarmCancel)}>
      <SidebarBody {...body} />
    </Warm.Provider>
  );
}
