import {
  useContext,
  useEffect,
  useRef,
  useState,
  type KeyboardEvent,
  type ReactNode,
  type Ref,
} from "react";
import { useTranslation } from "react-i18next";

import { errorCode, interruptTurn } from "../api";
import type { AgentCatalog, ErrorCode, Provider } from "../api/types.gen";
import type { TurnOrigin } from "../contract/events.gen";
import { formatNumber } from "../i18n/format";
import { Icon, type IconName } from "../shell/Icon";
import { usePopup } from "../shell/useMenu";
import type { BackgroundKind, BackgroundTask } from "../timeline/fold";
import { OpenSession } from "../timeline/SessionLink";
import { useFormatDuration, useNow } from "../timeline/time";
import { useToolName } from "../timeline/toolName";
import { capabilitiesOf, STOP_PENDING_MS, taskStoppable } from "./catalog";
import { TaskOutputView } from "./TaskOutput";
import { useFitAbove } from "./usagePopup";

// The kinds in the order the chip names them.
const KINDS: readonly BackgroundKind[] = [
  "shell",
  "monitor",
  "workflow",
  "agent",
  "job",
];

const kindCount = {
  shell: "bgShell",
  monitor: "bgMonitor",
  workflow: "bgWorkflow",
  agent: "bgAgent",
  job: "bgJob",
} as const satisfies Record<BackgroundKind, string>;

const kindIcons: Record<BackgroundKind, IconName> = {
  shell: "terminal",
  monitor: "eye",
  workflow: "stack",
  agent: "agent",
  job: "box",
};

// stoppable: the task's stop is offered now (taskStoppable on its agent's
// capabilities). Without taskStopInTurn that is no turn open, or a turn the
// agent began (a cover turn); the agent may still drop a stop taken in one,
// hence the release after STOP_PENDING_MS. A task that names no agent (a
// log without session.started) is the session's, as on the timeline.
function stoppable(
  catalog: AgentCatalog | undefined,
  task: BackgroundTask,
  provider: Provider | undefined,
  turnOpen: boolean,
  turnOrigin: TurnOrigin | undefined,
): boolean {
  const agent = (task.provider as Provider | undefined) ?? provider;
  return taskStoppable(capabilitiesOf(catalog, agent), turnOpen, turnOrigin);
}

function without(s: ReadonlySet<string>, id: string): ReadonlySet<string> {
  if (!s.has(id)) return s;
  const next = new Set(s);
  next.delete(id);
  return next;
}

// RunningChild is a session the composer's one started, while it runs.
export interface RunningChild {
  id: string;
  title: string;
  // When its turn began.
  startedAt?: string;
}

// Listed is a row of the popover: a task, or a running child (session, its
// id) as an agent.
type Listed = BackgroundTask & { session?: string };

const noChildren: readonly RunningChild[] = [];

function childRow(c: RunningChild): Listed {
  const key = `session:${c.id}`;
  return {
    taskId: key,
    rowKey: key,
    kind: "agent",
    label: c.title,
    startedAt: c.startedAt,
    hasOutput: false,
    session: c.id,
  };
}

// useStops stops background tasks one by one through the provider, a child by
// interrupting it. A stop the server took stays pending until the task leaves
// the list, at most STOP_PENDING_MS; a failed one can be tried again at once,
// its error shows until the next try.
function useStops(sessionId: string, tasks: readonly Listed[]) {
  const [stopping, setStopping] = useState<ReadonlySet<string>>(
    () => new Set(),
  );
  const [error, setError] = useState<ErrorCode | null>(null);
  const timers = useRef(new Map<string, ReturnType<typeof setTimeout>>());

  // A task that left the list is stopped: its id goes (a later task with
  // the same id starts with a live button).
  const stale = [...stopping].filter(
    (id) => !tasks.some((task) => task.taskId === id),
  );
  if (stale.length > 0) {
    setStopping((s) => {
      let next = s;
      for (const id of stale) next = without(next, id);
      return next;
    });
  }

  useEffect(() => {
    const pending = timers.current;
    return () => {
      for (const timer of pending.values()) clearTimeout(timer);
      pending.clear();
    };
  }, []);

  const release = (taskId: string) => {
    clearTimeout(timers.current.get(taskId));
    timers.current.delete(taskId);
    setStopping((s) => without(s, taskId));
  };

  const stop = ({ taskId, session }: Listed) => {
    clearTimeout(timers.current.get(taskId));
    timers.current.delete(taskId);
    setStopping((s) => new Set(s).add(taskId));
    setError(null);
    const sent =
      session !== undefined
        ? interruptTurn(session)
        : interruptTurn(sessionId, { taskId });
    sent.then(
      () => {
        timers.current.set(
          taskId,
          setTimeout(() => release(taskId), STOP_PENDING_MS),
        );
      },
      (err: unknown) => {
        setError(errorCode(err));
        release(taskId);
      },
    );
  };
  return { stopping, error, stop };
}

// BackgroundChip names the session's running background tasks, the open
// turn's foreground subagent calls and its running children in the composer's
// bar ("1 shell · 2 workflows"; on a phone the number alone) and opens their
// list above the composer: each task's kind (a subagent's type), label,
// command, latest activity, how long it runs and its stop. A foreground
// subagent has no stop of its own: it ends with its call or its turn. A
// shell's or a Monitor's row opens its output in the same popover, a child's
// its view. Nothing shows while none runs; the popover closes when the last
// one ends, unless its output is open.
export function BackgroundChip({
  sessionId,
  tasks: ownTasks,
  runningChildren = noChildren,
  turnOpen,
  turnOrigin,
  catalog,
  provider,
}: {
  sessionId: string;
  tasks: readonly BackgroundTask[];
  runningChildren?: readonly RunningChild[];
  // A turn runs, and who started it: an agent without taskStopInTurn
  // ignores a task's stop during the owner's turn, not during one it began.
  turnOpen: boolean;
  turnOrigin?: TurnOrigin;
  // The agent catalog: each task's provider declares whether it stops.
  catalog?: AgentCatalog;
  // The session's agent, for a task that names none.
  provider?: Provider;
}) {
  const { t } = useTranslation("composer");
  const openSession = useContext(OpenSession);
  const tasks: Listed[] = [...ownTasks, ...runningChildren.map(childRow)];
  const [open, setOpen, wrap] = usePopup();
  const chip = useRef<HTMLButtonElement>(null);
  const back = useRef<HTMLButtonElement>(null);
  const list = useRef<HTMLUListElement>(null);
  const dialog = useRef<HTMLDivElement>(null);
  useFitAbove(open, dialog);
  // The header's stop holds focus. Its unmount fires no blur: still set then.
  const stopAllFocused = useRef(false);
  // The task whose output shows, as last listed.
  const [detail, setDetail] = useState<BackgroundTask | null>(null);
  // The row to focus once the list is back.
  const [returnTo, setReturnTo] = useState<string | null>(null);
  const stops = useStops(sessionId, tasks);

  if (!open && detail !== null) setDetail(null);
  if (open && tasks.length === 0 && detail === null) setOpen(false);

  const detailId = detail?.taskId;
  useEffect(() => {
    if (detailId !== undefined) back.current?.focus();
  }, [detailId]);

  useEffect(() => {
    if (returnTo === null || detailId !== undefined) return;
    const rows = list.current?.querySelectorAll<HTMLElement>("[data-task]");
    [...(rows ?? [])]
      .find((row) => row.dataset.task === returnTo)
      ?.querySelector<HTMLElement>(".bg-task-open")
      ?.focus();
  }, [returnTo, detailId]);

  // A foreground subagent and a task the agent offers no stop for have none;
  // a child always has one. The header's stop shows only while it stops every
  // listed task.
  const canStop = (task: Listed) =>
    task.session !== undefined ||
    (task.foreground !== true &&
      task.noStop !== true &&
      stoppable(catalog, task, provider, turnOpen, turnOrigin));
  const allStoppable = tasks.length > 0 && tasks.every(canStop);

  // The header's stop went while it held focus: the chip takes it, so Escape
  // still closes the popover.
  useEffect(() => {
    if (open && allStoppable) return;
    const hadFocus = stopAllFocused.current;
    stopAllFocused.current = false;
    if (!open || !hadFocus) return;
    const active = document.activeElement;
    if (active === null || active === document.body) chip.current?.focus();
  }, [open, allStoppable]);

  const n = tasks.length;
  if (n === 0 && !(open && detail !== null)) return null;

  const kindName = (k: BackgroundKind) => t(`bgKind.${k}`);
  const summary = KINDS.map((k) => {
    const count = tasks.filter((task) => task.kind === k).length;
    return count > 0
      ? t(kindCount[k], { count, n: formatNumber(count) })
      : undefined;
  })
    .filter((s) => s !== undefined)
    .join(t("bgSeparator"));

  const stopAll = tasks.filter(
    (task) => canStop(task) && !stops.stopping.has(task.taskId),
  );

  const close = () => {
    setOpen(false);
    chip.current?.focus();
  };
  const onKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    if (!open || e.key !== "Escape") return;
    e.preventDefault();
    e.stopPropagation();
    close();
  };

  const stopButton = (task: Listed): ReactNode =>
    canStop(task) ? (
      <button
        className="bg-stop"
        type="button"
        disabled={stops.stopping.has(task.taskId)}
        aria-label={t("bgStop", { name: task.label })}
        title={t("bgStop", { name: task.label })}
        onClick={() => stops.stop(task)}
      >
        <Icon name="stop" />
      </button>
    ) : null;

  const shownDetail =
    detail && (tasks.find((x) => x.taskId === detail.taskId) ?? detail);
  const detailRuns =
    detail !== null && tasks.some((x) => x.taskId === detail.taskId);

  return (
    <div className="bg-wrap" ref={wrap} onKeyDown={onKeyDown}>
      {n > 0 && (
        <button
          ref={chip}
          className="bg-chip"
          type="button"
          aria-expanded={open}
          aria-haspopup="dialog"
          aria-label={t("bgChipLabel", { summary })}
          onClick={() => setOpen(!open)}
        >
          <Icon name="background" className="bg-spin" />
          <span className="bg-chip-sum">{summary}</span>
          <span className="bg-chip-n">{formatNumber(n)}</span>
        </button>
      )}
      {open && (
        <div
          ref={dialog}
          className={shownDetail ? "bg-pop wide" : "bg-pop"}
          role="dialog"
          aria-label={t("bgRunning", { count: n, n: formatNumber(n) })}
        >
          {shownDetail ? (
            <TaskOutputView
              key={`${sessionId}:${shownDetail.taskId}`}
              sessionId={sessionId}
              task={shownDetail}
              running={detailRuns}
              kind={kindName(shownDetail.kind)}
              stop={detailRuns ? stopButton(shownDetail) : null}
              backRef={back}
              onBack={() => {
                setReturnTo(shownDetail.taskId);
                setDetail(null);
              }}
            />
          ) : (
            <>
              <div className="bg-pop-h">
                <span>{t("bgRunning", { count: n, n: formatNumber(n) })}</span>
                <span className="grow" />
                {allStoppable && (
                  <button
                    className="bg-stop-all"
                    type="button"
                    aria-label={t("bgStopAllAria")}
                    disabled={stopAll.length === 0}
                    onFocus={() => {
                      stopAllFocused.current = true;
                    }}
                    onBlur={() => {
                      stopAllFocused.current = false;
                    }}
                    onClick={() => {
                      for (const task of stopAll) stops.stop(task);
                    }}
                  >
                    {t("bgStopAll")}
                  </button>
                )}
              </div>
              <TaskList
                listRef={list}
                tasks={tasks}
                kindName={kindName}
                stopButton={stopButton}
                onOpen={(task) => {
                  setReturnTo(null);
                  setDetail(task);
                }}
                onOpenSession={
                  openSession
                    ? (id) => {
                        setOpen(false);
                        openSession(id);
                      }
                    : undefined
                }
              />
            </>
          )}
          {stops.error && (
            <p className="bg-error" role="alert">
              {t(stops.error, { ns: "errors" })}
            </p>
          )}
        </div>
      )}
    </div>
  );
}

// TaskList is the popover's rows. Its clock ticks only while it shows.
function TaskList({
  listRef,
  tasks,
  kindName,
  stopButton,
  onOpen,
  onOpenSession,
}: {
  listRef: Ref<HTMLUListElement>;
  tasks: readonly Listed[];
  kindName: (k: BackgroundKind) => string;
  stopButton: (task: Listed) => ReactNode;
  onOpen: (task: BackgroundTask) => void;
  onOpenSession?: (id: string) => void;
}) {
  const { t } = useTranslation("composer");
  const toolName = useToolName();
  const now = useNow();
  const duration = useFormatDuration();
  return (
    <ul className="bg-tasks" ref={listRef}>
      {tasks.map((task) => {
        const start =
          task.startedAt !== undefined ? Date.parse(task.startedAt) : NaN;
        const agentType = task.kind === "agent" ? task.agentType : undefined;
        const { session } = task;
        // A child's row opens its view, one with an output that.
        const opens =
          session !== undefined
            ? onOpenSession && {
                title: t("bgOpenSession", { name: task.label }),
                onClick: () => onOpenSession(session),
              }
            : task.hasOutput
              ? {
                  title: t("bgShowOutput", { name: task.label }),
                  onClick: () => onOpen(task),
                }
              : undefined;
        const body = (
          <>
            <span className="bg-k" aria-hidden="true">
              <Icon name={kindIcons[task.kind]} />
            </span>
            <span className="bg-main">
              <span className="bg-lbl" title={task.label}>
                <span className="bg-kind" title={agentType}>
                  {agentType ?? kindName(task.kind)}
                </span>
                <span className="bg-name">{task.label}</span>
              </span>
              {task.command !== undefined && (
                <span className="bg-cmd" title={task.command}>
                  {task.command}
                </span>
              )}
              {(task.activity?.tool !== undefined ||
                task.activity?.text !== undefined) && (
                <span className="bg-act">
                  {task.activity.tool !== undefined && (
                    <span className="bg-tool">
                      {toolName(task.activity.tool)}
                    </span>
                  )}
                  {task.activity.text !== undefined && (
                    <span className="bg-txt" title={task.activity.text}>
                      {task.activity.text}
                    </span>
                  )}
                  {task.toolUses !== undefined && task.toolUses > 0 && (
                    <span className="bg-uses">
                      {t("bgToolUses", {
                        count: task.toolUses,
                        n: formatNumber(task.toolUses),
                      })}
                    </span>
                  )}
                </span>
              )}
            </span>
          </>
        );
        return (
          <li key={task.taskId} className="bg-task" data-task={task.taskId}>
            {opens ? (
              <button className="bg-task-open" type="button" {...opens}>
                {body}
              </button>
            ) : (
              <div className="bg-task-open">{body}</div>
            )}
            <span className="bg-side">
              {!Number.isNaN(start) && (
                <span className="bg-el">{duration(now - start)}</span>
              )}
              {stopButton(task)}
            </span>
          </li>
        );
      })}
    </ul>
  );
}
