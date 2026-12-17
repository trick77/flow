import {
  memo,
  useContext,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  type ReactNode,
} from "react";
import { useTranslation } from "react-i18next";

import { errorCode, interruptTurn } from "../api";
import type { ErrorCode } from "../api/types.gen";
import { STOP_PENDING_MS } from "../composer/catalog";
import {
  TOOL_KIND_VALUES,
  TURN_TRIGGER_VALUES,
  type ToolKind,
  type TurnTrigger,
} from "../contract/events.gen";
import { formatCompact, formatNumber, formatTime } from "../i18n/format";
import { Roll } from "../Roll";
import { Icon, type IconName } from "../shell/Icon";
import {
  type ActivityRow,
  type FoldItem,
  isWorkflow,
  type NoteRow,
  type RawRow,
  type TaskRow,
  taskRuns,
  type Thinking,
  type ThoughtRow,
  type ToolRow,
  type ToolTask,
} from "./fold";
import { Markdown } from "./Markdown";
import { revealKey, useRevealAsk, useShownCall } from "./reveal";
import {
  formatWhen,
  scheduleFacts,
  scheduleTool,
  type ScheduleFacts,
  type ScheduleTool,
} from "./schedule";
import { useFormatDuration, useNow } from "./time";
import { shortId } from "../preview/previewLink";
import { shownStatus, statusClass, statusKey } from "../sidebar/status";
import { ListedSession, SessionLink } from "./SessionLink";
import {
  type FlowTool,
  flowToolSessions,
  flowToolTarget,
  mcpName,
  useToolName,
} from "./toolName";
import { WorkingDots } from "./WorkingDots";

const kindIcons: Record<ToolKind, IconName> = {
  read: "eye",
  edit: "edit",
  write: "file",
  search: "search",
  bash: "run",
  web: "external",
  todo: "list",
  subagent: "agent",
  mcp: "plug",
  question: "help",
  plan: "map",
  other: "box",
};

// knownKind maps a tool kind this build does not know to other: enum values
// may grow (docs/events.md).
function knownKind(kind: string): ToolKind {
  return TOOL_KIND_VALUES.includes(kind as ToolKind)
    ? (kind as ToolKind)
    : "other";
}

type Tone = "ok" | "bad" | undefined;

function Summary({ tone, children }: { tone?: Tone; children: ReactNode }) {
  return <span className={tone ? `tsrc ${tone}` : "tsrc"}>{children}</span>;
}

// Lines is "+18 −4"; a zero removal is left out unless always is set; nothing
// when both are zero.
export function Lines({
  added,
  removed,
  always = false,
}: {
  added?: number;
  removed?: number;
  always?: boolean;
}) {
  const { t } = useTranslation("timeline");
  if ((added ?? 0) === 0 && (removed ?? 0) === 0) return null;
  const showRemoved = removed !== undefined && (always || removed > 0);
  return (
    <>
      {added !== undefined && (
        <span className="add">
          {t("linesAdded", { n: formatNumber(added) })}
        </span>
      )}
      {added !== undefined && showRemoved && " "}
      {showRemoved && (
        <span className="del">
          {t("linesRemoved", { n: formatNumber(removed) })}
        </span>
      )}
    </>
  );
}

// ToolSummary is the right-hand fact of a finished tool row: results, tests,
// +/− lines, a failure. Its tone is rowFailed's, the rule the folded line
// counts by.
function ToolSummary({ row }: { row: ToolRow }) {
  const { t } = useTranslation("timeline");
  const fin = row.finished;
  if (!fin) return null;
  const failed = rowFailed(row);
  const task = row.task;
  // A task that failed, was stopped or paused says so over its call's own
  // result; a background one says whether it still runs.
  if (task?.status !== undefined && task.status !== "completed") {
    return (
      <Summary tone={failed ? "bad" : undefined}>
        {t(`taskStatus.${task.status}`)}
      </Summary>
    );
  }
  if (task?.background) {
    const runs = taskRuns(task);
    // An ambient task without an end shows nothing.
    if (!task.status && !runs) return null;
    return (
      <Summary tone={failed ? "bad" : undefined}>
        {runs ? t("taskRunning") : t("taskStatus.completed")}
      </Summary>
    );
  }
  const r = fin.result ?? {};
  const fact = (ok?: Tone): Tone => (failed ? "bad" : ok);
  if (fin.status === "denied" || row.refused !== undefined) {
    return <Summary tone={fact()}>{t("toolDenied")}</Summary>;
  }
  if (fin.status === "interrupted") {
    return <Summary tone={fact()}>{t("toolInterrupted")}</Summary>;
  }
  if (r.testsFailed !== undefined && r.testsFailed > 0) {
    const total = r.testsFailed + (r.testsPassed ?? 0);
    return (
      <Summary tone={fact()}>
        {t("testsFailed", {
          failed: formatNumber(r.testsFailed),
          total: formatNumber(total),
        })}
      </Summary>
    );
  }
  if (r.testsPassed !== undefined) {
    return (
      <Summary tone={fact("ok")}>
        {t("testsPassed", { n: formatNumber(r.testsPassed) })}
      </Summary>
    );
  }
  if (r.matches !== undefined) {
    return (
      <Summary tone={fact()}>
        {t("results", { count: r.matches, n: formatNumber(r.matches) })}
      </Summary>
    );
  }
  // A change without lines (a binary file) falls through to the rest.
  if ((r.added ?? 0) !== 0 || (r.removed ?? 0) !== 0) {
    return (
      <Summary tone={fact()}>
        <Lines added={r.added} removed={r.removed} />
      </Summary>
    );
  }
  if (r.pullRequest) {
    return (
      <Summary tone={fact()}>
        {t("pullRequest", { n: formatNumber(r.pullRequest.number) })}
      </Summary>
    );
  }
  if (failed) {
    return <Summary tone="bad">{t("toolFailed")}</Summary>;
  }
  return null;
}

// flowVerb is the Flow tool whose own verb the row says: while it runs and
// once it worked. A call that failed, was denied or never returned makes no
// such claim; it reads as the kind's verb and the tool's name.
function flowVerb(row: ToolRow, running: boolean): FlowTool | undefined {
  const flow = mcpName(row.name)?.flow;
  if (flow === undefined) return undefined;
  return running || row.finished?.status === "ok" ? flow : undefined;
}

// toolHasTarget: ToolTarget shows something for the row. The todo list has
// no target, its verb says it all; so does a Flow tool whose input names
// nothing the owner would recognise.
export function toolHasTarget(row: ToolRow, running: boolean): boolean {
  const flow = flowVerb(row, running);
  if (flow !== undefined) {
    return (
      flowToolTarget(flow, row.input) !== undefined ||
      flowToolSessions(flow, row.input).length > 0
    );
  }
  return knownKind(row.kind) !== "todo";
}

// FlowSessions names the sessions a Flow call is about, each a link by its
// title (its short id while the list does not know it). While a wait runs,
// each says its status: the row alone tells whether the waited-for work
// moves. plain: no links (inside a button).
function FlowSessions({
  ids,
  live,
  plain,
}: {
  ids: string[];
  live: boolean;
  plain: boolean;
}) {
  const { t } = useTranslation("timeline");
  const { t: ts } = useTranslation("sidebar");
  const listed = useContext(ListedSession);
  return (
    <>
      {ids.map((id, i) => {
        const s = listed?.(id);
        const name = s?.title || shortId(id) || id;
        return (
          <span key={id}>
            {i > 0 && t("listSeparator")}
            {plain ? (
              name
            ) : (
              <SessionLink id={id} listedOnly>
                {name}
              </SessionLink>
            )}
            {live && s !== undefined && (
              <>
                {t("separator")}
                <span className={`status ${statusClass(shownStatus(s))}`}>
                  {ts(statusKey(shownStatus(s)))}
                </span>
              </>
            )}
          </span>
        );
      })}
    </>
  );
}

// ToolTarget is what the tool works on: the path, command, pattern, URL, or
// for agents and tools without one, their name. An MCP tool reads as its
// name, the raw one on hover.
export function ToolTarget({
  row,
  running,
  plain = false,
}: {
  row: ToolRow;
  running: boolean;
  // plain: inside a button (the fold's live line), so no links.
  plain?: boolean;
}) {
  const { t } = useTranslation("timeline");
  const toolName = useToolName();
  if (!toolHasTarget(row, running)) return null;
  const flow = flowVerb(row, running);
  if (flow !== undefined) {
    const target = flowToolTarget(flow, row.input);
    if (target !== undefined) return <span>{target}</span>;
    return (
      <FlowSessions
        ids={flowToolSessions(flow, row.input)}
        live={running && flow === "wait_for_sessions"}
        plain={plain}
      />
    );
  }
  if (
    mcpName(row.name) !== undefined &&
    row.path === undefined &&
    row.command === undefined
  ) {
    return <span title={row.name}>{toolName(row.name)}</span>;
  }
  const kind = knownKind(row.kind);
  switch (kind) {
    case "search":
      return (
        <>
          <span className="mono">{row.pattern ?? row.path ?? row.name}</span>
          {row.pattern !== undefined && row.path !== undefined && (
            <>
              {" "}
              {t("searchIn")} <span className="mono">{row.path}</span>
            </>
          )}
        </>
      );
    case "bash":
      return (
        <span className="mono">
          {row.command ?? row.description ?? row.name}
        </span>
      );
    case "web":
      return <span className="mono">{row.url ?? row.pattern ?? row.name}</span>;
    case "subagent":
      return <span>{row.description ?? row.name}</span>;
    case "mcp":
    case "question":
    case "plan":
    case "other":
      return (
        <span className="mono">{row.path ?? row.command ?? row.name}</span>
      );
    default:
      return <span className="mono">{row.path ?? row.name}</span>;
  }
}

// toolVerb is the row's verb: running or done, Created for a new file.
export function useToolVerb(): (row: ToolRow, running: boolean) => string {
  const { t } = useTranslation("timeline");
  return (row, running) => {
    const flow = flowVerb(row, running);
    if (flow !== undefined) {
      return t(`flowTools.${flow}.${running ? "running" : "done"}`);
    }
    const kind = knownKind(row.kind);
    if (running) return t(`verbsRunning.${kind}`);
    if (kind === "write" && row.finished?.result?.created) return t("created");
    return t(`verbs.${kind}`);
  };
}

function TraceIcon({ spin, name }: { spin: boolean; name: IconName }) {
  return (
    <span className="ticon">
      {spin ? <span className="spin" /> : <Icon name={name} />}
    </span>
  );
}

// rawText is raw content as the owner reads it: a string as is (a truncated
// payload is the start of its JSON), anything else as indented JSON.
export function rawText(v: unknown): string {
  if (typeof v === "string") return v;
  return JSON.stringify(v, null, 2) ?? "";
}

// RawBlock is one labelled piece of raw content, marked when the writer cut it.
// reveal: it is a disclosure's root and fades in; inside an element that
// already does, it stays still (a nested fade doubles the settle).
function RawBlock({
  label,
  value,
  truncated,
  reveal = true,
}: {
  label?: string;
  value: unknown;
  truncated?: boolean;
  reveal?: boolean;
}) {
  const { t } = useTranslation("timeline");
  const r = reveal ? " reveal" : "";
  return (
    <>
      {label && <div className={`verb${r}`}>{label}</div>}
      <pre className={`cmd${r}`}>{rawText(value)}</pre>
      {truncated && <div className={`tsrc${r}`}>{t("rawTruncated")}</div>}
    </>
  );
}

// Toggle is the collapsible header of a generic row: its text and a chevron.
function Toggle({
  open,
  onToggle,
  children,
}: {
  open: boolean;
  onToggle: () => void;
  children: ReactNode;
}) {
  return (
    <button
      className="fold-btn"
      type="button"
      aria-expanded={open}
      onClick={onToggle}
    >
      <span>{children}</span>
      <span className="chev" />
    </button>
  );
}

// UnknownToolDetails is all Flow has of a tool the adapter does not know: its
// input and its result, as the provider gave them.
function UnknownToolDetails({ row }: { row: ToolRow }) {
  const { t } = useTranslation("timeline");
  const fin = row.finished;
  return (
    <>
      {row.input !== undefined && (
        <RawBlock
          label={t("rawInput")}
          value={row.input}
          truncated={row.inputTruncated}
        />
      )}
      {fin?.rawResult !== undefined ? (
        <RawBlock
          label={t("rawResult")}
          value={fin.rawResult}
          truncated={fin.rawResultTruncated}
        />
      ) : (
        fin?.output !== undefined && (
          <RawBlock
            label={t("rawResult")}
            value={fin.output}
            truncated={fin.outputTruncated}
          />
        )
      )}
    </>
  );
}

// Verb is a step's verb. followed: something comes after it on the line,
// and a real space separates the two, so the line's accessible name and a
// copy of it read as words; .verb.spaced takes the space's width off the
// margin. Without anything after it, neither space nor class.
function Verb({ text, followed }: { text: string; followed: boolean }) {
  if (!followed) return <span className="verb">{text}</span>;
  return (
    <>
      <span className="verb spaced">{text}</span>{" "}
    </>
  );
}

// ToolHead is a call's verb, running or done, and its target. A workflow
// and the schedule tools say what they are in their own words.
function ToolHead({
  row,
  running,
  plain = false,
}: {
  row: ToolRow;
  running: boolean;
  plain?: boolean;
}) {
  const { t } = useTranslation("timeline");
  const verb = useToolVerb();
  if (running && row.held !== undefined) {
    return (
      <>
        <Verb
          text={t("toolHeld", { n: formatNumber(row.held) })}
          followed={toolHasTarget(row, running)}
        />
        <ToolTarget row={row} running={running} plain={plain} />
      </>
    );
  }
  if (isWorkflow(row.task)) {
    return <WorkflowHead task={row.task!} />;
  }
  const sched = scheduleTool(row.name);
  if (sched !== undefined) {
    return <ScheduleHead row={row} tool={sched} running={running} />;
  }
  return (
    <>
      <Verb text={verb(row, running)} followed={toolHasTarget(row, running)} />
      <ToolTarget row={row} running={running} plain={plain} />
    </>
  );
}

// A running call shows its clock only past this: a quick one stays quiet.
const TOOL_ELAPSED_AFTER_MS = 10_000;

// ToolElapsed is how long a running call has run, once that is long enough
// to be worth saying: a long command is visibly alive.
function ToolElapsed({ startedAt }: { startedAt: string }) {
  const now = useNow();
  const duration = useFormatDuration();
  const start = Date.parse(startedAt);
  if (Number.isNaN(start)) return null;
  const ms = now - start;
  if (ms < TOOL_ELAPSED_AFTER_MS) return null;
  return <Summary>{duration(ms)}</Summary>;
}

// TaskStop stops just this background task through the provider (a
// workflow, a subagent, a shell task): the turn and the other tasks go on.
// A stop the server took stays pending until the task reports its end (the
// row then drops the button), the row goes, or STOP_PENDING_MS pass (the
// provider may have dropped it); a failed one can be tried again at once.
function TaskStop({
  taskId,
  name,
  sessionId,
  onError,
}: {
  taskId: string;
  name: string;
  sessionId: string;
  onError: (code: ErrorCode | null) => void;
}) {
  const { t } = useTranslation("timeline");
  const [stopping, setStopping] = useState(false);
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  // An answer that comes after the button went arms no timer and sets no
  // state of its own; a refusal still reaches the row (the button may come
  // back elsewhere in it).
  const mounted = useRef(true);
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
      clearTimeout(timer.current);
    };
  }, []);
  const stop = () => {
    clearTimeout(timer.current);
    setStopping(true);
    onError(null);
    interruptTurn(sessionId, { taskId }).then(
      () => {
        if (!mounted.current) return;
        timer.current = setTimeout(() => setStopping(false), STOP_PENDING_MS);
      },
      (err: unknown) => {
        onError(errorCode(err));
        if (mounted.current) setStopping(false);
      },
    );
  };
  return (
    <button
      className="shell-stop task-stop"
      type="button"
      disabled={stopping}
      aria-label={t("taskStopAria", { name })}
      onClick={stop}
    >
      <Icon name="stop" />
      {stopping ? t("taskStopping") : t("taskStop")}
    </button>
  );
}

// useTaskStop is a running background task's stop and the error of its last
// try; nothing for a task that does not run, one the agent offers no stop
// for (noStop), or without a session to stop it in. The error goes while no stop is offered: offered again, it starts
// clean.
function useTaskStop(
  task: ToolTask | TaskRow | undefined,
  live: boolean,
  name: string,
  sessionId?: string,
): { stop: ReactNode; error: ReactNode } {
  const { t } = useTranslation("timeline");
  const [error, setError] = useState<ErrorCode | null>(null);
  const runs =
    live && task !== undefined && taskRuns(task) && task.noStop !== true;
  if (!runs || sessionId === undefined) {
    if (error !== null) setError(null);
    return { stop: null, error: null };
  }
  return {
    stop: (
      <TaskStop
        taskId={task.taskId}
        name={name}
        sessionId={sessionId}
        onError={setError}
      />
    ),
    error: error && (
      <p className="card-error" role="alert">
        {t(error, { ns: "errors" })}
      </p>
    ),
  };
}

// TaskFacts is a workflow's state, how long it ran and what it used:
// "running · 1m 05s · 43.6K tokens · 3 tool uses".
function TaskFacts({
  task,
  failed,
}: {
  task: ToolTask | TaskRow;
  failed: boolean;
}) {
  const { t } = useTranslation("timeline");
  const duration = useFormatDuration();
  const runs = taskRuns(task);
  const u = task.usage;
  const parts: ReactNode[] = [];
  parts.push(
    task.status
      ? t(`taskStatus.${task.status}`)
      : runs && t("taskStatusRunning"),
  );
  if (runs && task.startedAt !== undefined) {
    parts.push(<TaskElapsed key="clock" startedAt={task.startedAt} />);
  } else if (u?.durationMs !== undefined) {
    parts.push(duration(u.durationMs));
  }
  if (u?.tokens !== undefined && u.tokens > 0) {
    parts.push(
      <span
        key="tokens"
        title={t("taskTokensTitle", {
          count: u.tokens,
          n: formatNumber(u.tokens),
        })}
      >
        {t("taskTokens", { count: u.tokens, n: formatCompact(u.tokens) })}
      </span>,
    );
  }
  if (u?.toolUses !== undefined && u.toolUses > 0) {
    parts.push(
      t("taskToolUses", { count: u.toolUses, n: formatNumber(u.toolUses) }),
    );
  }
  const shown = parts.filter((p) => p !== false && p !== undefined && p !== "");
  if (shown.length === 0) return null;
  return (
    <Summary tone={failed ? "bad" : undefined}>
      {shown.map((p, i) => (
        <span key={i}>
          {i > 0 && t("separator")}
          {p}
        </span>
      ))}
    </Summary>
  );
}

// TaskElapsed is a running task's clock from its start.
function TaskElapsed({ startedAt }: { startedAt: string }) {
  const now = useNow();
  const duration = useFormatDuration();
  const start = Date.parse(startedAt);
  if (Number.isNaN(start)) return null;
  return <>{duration(now - start)}</>;
}

// WorkflowHead is a workflow's verb, running or done, and its name.
function WorkflowHead({ task }: { task: ToolTask | TaskRow }) {
  const { t } = useTranslation("timeline");
  const name = task.workflowName;
  return (
    <>
      <Verb
        text={t(taskRuns(task) ? "workflowRunning" : "workflowRan")}
        followed={name !== undefined}
      />
      {name !== undefined && <span>{name}</span>}
    </>
  );
}

// workflowScript is the script a Workflow call ran, when its input has it.
function workflowScript(input: unknown): string | undefined {
  if (input === null || typeof input !== "object") return undefined;
  const s = (input as { script?: unknown }).script;
  return typeof s === "string" && s !== "" ? s : undefined;
}

// WorkflowRowView is a workflow script the agent runs in the background: its
// name, state, clock and usage, a stop while it runs, and the script on
// demand. row is the Workflow call's row, or the task's own row.
function WorkflowRowView({
  row,
  live,
  sessionId,
}: {
  row: ToolRow | TaskRow;
  live: boolean;
  sessionId?: string;
}) {
  const { t } = useTranslation("timeline");
  const [open, setOpen] = useState(false);
  const task = row.type === "tool" ? row.task! : row;
  const name = task.workflowName ?? t("workflowRan");
  const { stop, error } = useTaskStop(task, live, name, sessionId);
  const script = row.type === "tool" ? workflowScript(row.input) : undefined;
  const head = <WorkflowHead task={task} />;
  return (
    <div
      className={row.nested ? "trow wf nested" : "trow wf"}
      data-testid={row.key}
      title={task.summary}
    >
      <TraceIcon spin={live && taskRuns(task)} name="stack" />
      <div className="ttext">
        {script !== undefined ? (
          <Toggle open={open} onToggle={() => setOpen(!open)}>
            {head}
          </Toggle>
        ) : (
          head
        )}
        {open && script !== undefined && (
          <RawBlock label={t("workflowScript")} value={script} />
        )}
        {error}
      </div>
      <TaskFacts task={task} failed={rowFailed(row)} />
      {stop}
    </div>
  );
}

// ScheduleHead is a schedule tool's verb and what it scheduled: when a
// wake-up fires, a prompt's schedule, the id cancelled.
function ScheduleHead({
  row,
  tool,
  running,
}: {
  row: ToolRow;
  tool: ScheduleTool;
  running: boolean;
}) {
  const { t } = useTranslation("timeline");
  const duration = useFormatDuration();
  const f = scheduleFacts(row, tool);
  const verb = t(`scheduleTools.${tool}${running ? "Running" : ""}`);
  let target: ReactNode = null;
  switch (tool) {
    case "wakeup":
      if (f.delayMs !== undefined) {
        target = (
          <span>
            {f.at !== undefined
              ? t("wakeupWhen", {
                  duration: duration(f.delayMs),
                  time: formatWhen(f.at),
                })
              : t("wakeupIn", { duration: duration(f.delayMs) })}
          </span>
        );
      }
      break;
    case "cronCreate":
      if (f.humanSchedule !== undefined) {
        target = <span>{f.humanSchedule}</span>;
      } else if (f.cron !== undefined) {
        target = <span className="mono">{f.cron}</span>;
      }
      break;
    case "cronDelete":
      if (f.id !== undefined) target = <span className="mono">{f.id}</span>;
      break;
    case "cronList":
      break;
  }
  return (
    <>
      <Verb text={verb} followed={target !== null} />
      {target}
    </>
  );
}

// ScheduleSummary is the right-hand fact of a schedule tool's row: whether a
// prompt repeats, how many the list found.
function ScheduleSummary({
  f,
  tool,
}: {
  f: ScheduleFacts;
  tool: ScheduleTool;
}) {
  const { t } = useTranslation("timeline");
  if (tool === "cronCreate" && f.recurring !== undefined) {
    return (
      <Summary>{t(f.recurring ? "scheduleRecurring" : "scheduleOnce")}</Summary>
    );
  }
  if (tool === "cronList" && f.jobs !== undefined) {
    const n = f.jobs.length;
    return (
      <Summary>{t("scheduleCount", { count: n, n: formatNumber(n) })}</Summary>
    );
  }
  return null;
}

// ScheduleDetails is what opens below a schedule tool's row: the wake-up's
// reason and prompt, the prompt's schedule, next run and id, the jobs listed.
function ScheduleDetails({ f, row }: { f: ScheduleFacts; row: ToolRow }) {
  const { t } = useTranslation("timeline");
  const fields: [string, ReactNode][] = [];
  if (f.reason !== undefined) {
    fields.push([t("scheduleField.reason"), f.reason]);
  }
  if (f.prompt !== undefined) {
    fields.push([t("scheduleField.prompt"), f.prompt]);
  }
  if (f.cron !== undefined) {
    fields.push([
      t("scheduleField.schedule"),
      <span className="mono">{f.cron}</span>,
    ]);
  }
  if (f.next !== undefined) {
    fields.push([t("scheduleField.next"), formatWhen(f.next)]);
  }
  if (f.id !== undefined) {
    fields.push([t("scheduleField.id"), <span className="mono">{f.id}</span>]);
  }
  const fin = row.finished;
  // A failure says why in its text result; the list shows its jobs.
  const failed = fin !== undefined && fin.status !== "ok";
  return (
    <div className="sched-details reveal">
      {fields.length > 0 && (
        <dl className="sched-fields">
          {fields.map(([k, v]) => (
            <div key={k}>
              <dt>{k}</dt>
              <dd>{v}</dd>
            </div>
          ))}
        </dl>
      )}
      {f.jobs !== undefined && f.jobs.length > 0 && (
        <ul className="sched-jobs">
          {f.jobs.map((j, i) => (
            <li key={j.id ?? i}>
              {j.schedule !== undefined && (
                <span className="sched-when">{j.schedule}</span>
              )}
              {j.prompt !== undefined && <span>{j.prompt}</span>}
              {j.id !== undefined && <span className="mono">{j.id}</span>}
            </li>
          ))}
        </ul>
      )}
      {(failed || (fields.length === 0 && f.jobs === undefined)) &&
        fin?.output !== undefined && (
          <RawBlock
            label={t("rawResult")}
            value={fin.output}
            truncated={fin.outputTruncated}
            reveal={false}
          />
        )}
    </div>
  );
}

// ScheduleRowView is a call of one of Claude's schedule tools: a readable
// line, its details on demand.
function ScheduleRowView({
  row,
  live,
  tool,
}: {
  row: ToolRow;
  live: boolean;
  tool: ScheduleTool;
}) {
  const [open, setOpen] = useState(false);
  const running = live && !row.finished;
  const f = scheduleFacts(row, tool);
  const fin = row.finished;
  const plain = fin === undefined || fin.status === "ok";
  return (
    <div className={row.nested ? "trow nested" : "trow"} data-testid={row.key}>
      <TraceIcon spin={running} name="clock" />
      <div className="ttext">
        <Toggle open={open} onToggle={() => setOpen(!open)}>
          <ScheduleHead row={row} tool={tool} running={running} />
        </Toggle>
        {open && <ScheduleDetails f={f} row={row} />}
      </div>
      {running && row.startedAt !== undefined ? (
        <ToolElapsed startedAt={row.startedAt} />
      ) : plain ? (
        <ScheduleSummary f={f} tool={tool} />
      ) : (
        <ToolSummary row={row} />
      )}
    </div>
  );
}

function ToolRowView({
  row,
  live,
  sessionId,
}: {
  row: ToolRow;
  live: boolean;
  sessionId?: string;
}) {
  if (isWorkflow(row.task)) {
    return <WorkflowRowView row={row} live={live} sessionId={sessionId} />;
  }
  const sched = scheduleTool(row.name);
  if (sched !== undefined) {
    return <ScheduleRowView row={row} live={live} tool={sched} />;
  }
  return <CallRowView row={row} live={live} sessionId={sessionId} />;
}

function CallRowView({
  row,
  live,
  sessionId,
}: {
  row: ToolRow;
  live: boolean;
  sessionId?: string;
}) {
  const { t } = useTranslation("timeline");
  const [open, setOpen] = useState(false);
  // The verb says whether the call returned; the spinner whether its work,
  // a background task's included, goes on.
  const running = live && !row.finished;
  // Held by the load admission: it waits, nothing runs yet.
  const held = running && row.held !== undefined;
  const spin = live && rowRunning(row) && !held;
  const kind = knownKind(row.kind);
  const fin = row.finished;
  const { stop, error } = useTaskStop(
    row.task,
    live,
    row.description ?? row.command ?? row.name,
    sessionId,
  );
  // A tool the adapter does not know: name, input and result, collapsible.
  const generic =
    kind === "other" &&
    (row.input !== undefined ||
      fin?.rawResult !== undefined ||
      fin?.output !== undefined);
  // A command: the row's line cuts it, the whole of it opens below, wrapped.
  const command = kind === "bash" && row.command !== undefined;
  // A call that exited non-zero says so faintly once opened, not as a
  // failure; the code alone makes a row open.
  const exitCode = fin?.result?.exitCode;
  const exited = exitCode !== undefined && exitCode !== 0;
  const refused = row.refused !== undefined;
  const opens = generic || command || exited || refused;
  // The call asked for from outside (a unit's line, the units table) stays
  // marked while the slip says it is the one shown.
  const shown = useShownCall() === row.key;
  // A head that opens the row sits in its toggle button: no links in it.
  const head = <ToolHead row={row} running={running} plain={opens} />;
  return (
    <div
      className={`trow${row.nested ? " nested" : ""}${shown ? " shown" : ""}`}
      data-testid={row.key}
      title={row.task?.summary}
      aria-current={shown ? "true" : undefined}
    >
      <TraceIcon spin={spin} name={held ? "clock" : kindIcons[kind]} />
      {opens ? (
        <div className="ttext">
          <Toggle open={open} onToggle={() => setOpen(!open)}>
            {head}
          </Toggle>
          {open && generic && <UnknownToolDetails row={row} />}
          {open && !generic && command && (
            <pre className="cmd cmd-wrap reveal">{row.command}</pre>
          )}
          {open && exited && (
            <div className="tsrc reveal">
              {t("exitCode", { code: formatNumber(exitCode) })}
            </div>
          )}
          {open && refused && (
            <div className="tsrc reveal">
              {t("toolRefused", { reason: row.refused })}
            </div>
          )}
          {error}
        </div>
      ) : error ? (
        <div className="ttext">
          {head}
          {error}
        </div>
      ) : (
        <span className="ttext">{head}</span>
      )}
      {held ? null : running && row.startedAt !== undefined ? (
        <ToolElapsed startedAt={row.startedAt} />
      ) : (
        <ToolSummary row={row} />
      )}
      {stop}
    </div>
  );
}

// Output this many lines or shorter shows open at first.
const SHELL_OPEN_LINES = 20;

// outputLines counts a command's output lines; a final newline ends the
// last line, it starts none.
function outputLines(s: string): number {
  const body = s.endsWith("\n") ? s.slice(0, -1) : s;
  return body === "" ? 0 : body.split("\n").length;
}

// ShellStatus is how the owner's command ended, and how long it took, so a
// command that printed nothing does not read as hung: killed, a non-zero exit
// code, failed, denied; on ok, exit 0 when there is a result (a zero exit code
// is dropped on the wire, the result comes empty), else done. The duration
// follows from a second on; a command that left processes running shows
// none, its final end repeats the first one's.
function ShellStatus({ row }: { row: ToolRow }) {
  const { t } = useTranslation("timeline");
  const duration = useFormatDuration();
  const fin = row.finished;
  if (!fin) return null;
  const code = fin.result?.exitCode;
  const show = (outcome: string, tone?: Tone) => {
    // Durations read in whole seconds: under one there is none to tell.
    const took =
      !row.wasDetached && fin.durationMs !== undefined && fin.durationMs >= 1000
        ? t("separator") + duration(fin.durationMs)
        : "";
    return <Summary tone={tone}>{outcome + took}</Summary>;
  };
  if (fin.status === "interrupted") return show(t("shellKilled"), "bad");
  if (code !== undefined && code !== 0) {
    return show(t("shellExit", { code: formatNumber(code) }), "bad");
  }
  if (fin.status === "error") return show(t("shellFailed"), "bad");
  if (fin.status === "denied") return show(t("toolDenied"), "bad");
  if (fin.status !== "ok") return null;
  return show(
    fin.result ? t("shellExit", { code: formatNumber(0) }) : t("shellDone"),
  );
}

// ShellStop stops just this command's run: the command while it runs, the
// processes it left running after it exited.
function ShellStop({
  row,
  sessionId,
  onError,
}: {
  row: ToolRow;
  sessionId: string;
  onError: (code: ErrorCode | null) => void;
}) {
  const { t } = useTranslation("timeline");
  const [stopping, setStopping] = useState(false);
  if (row.runId === undefined) return null;
  const runId = row.runId;
  const stop = () => {
    setStopping(true);
    onError(null);
    interruptTurn(sessionId, { shells: true, runId })
      .catch((err: unknown) => onError(errorCode(err)))
      .finally(() => setStopping(false));
  };
  return (
    <button
      className="shell-stop"
      type="button"
      disabled={stopping}
      aria-label={t("shellStopAria", { command: row.command ?? row.name })}
      onClick={stop}
    >
      <Icon name="stop" />
      {t("shellStop")}
    </button>
  );
}

// UserShellRow is a command the owner ran in bash mode: on the user's side,
// its command, its output (open at first unless long) and how it ended. It
// spins until it finished, whether a turn runs or not; processes it left
// running show as in the background until they end. Either can be stopped
// here, unless readOnly.
export function UserShellRow({
  row,
  itemKey,
  sessionId,
  readOnly = false,
}: {
  row: ToolRow;
  itemKey: string;
  sessionId: string;
  readOnly?: boolean;
}) {
  const { t } = useTranslation("timeline");
  const [toggled, setToggled] = useState<boolean>();
  const [error, setError] = useState<ErrorCode | null>(null);
  const fin = row.finished;
  const detached = fin !== undefined && row.detached === true;
  const live = !fin || detached;
  const output = fin?.output ?? "";
  const lines = outputLines(output);
  const open = toggled ?? lines <= SHELL_OPEN_LINES;
  // Only the owner's click fades the output in: a short output mounts open.
  const reveal = toggled !== undefined ? " reveal" : "";
  const start = row.startedAt !== undefined ? Date.parse(row.startedAt) : NaN;
  return (
    <div className="u-shell" data-testid={itemKey}>
      <div
        className={fin ? "shell" : "shell running"}
        role="group"
        aria-label={t("shellLabel")}
      >
        <div className="shell-head">
          <span className="shell-mark" aria-hidden="true">
            !
          </span>
          <span className="shell-cmd">{row.command ?? row.name}</span>
          {!fin && (
            <span className="spin" role="img" aria-label={t("shellRunning")} />
          )}
          {!fin && row.startedAt !== undefined && (
            <ToolElapsed startedAt={row.startedAt} />
          )}
          {detached && (
            <span className="shell-bg">
              <span className="shell-bg-dot" aria-hidden="true" />
              {t("shellBackground")}
            </span>
          )}
          {live && !readOnly && (
            <ShellStop row={row} sessionId={sessionId} onError={setError} />
          )}
          {!detached && <ShellStatus row={row} />}
        </div>
        {live && error && (
          <p className="card-error" role="alert">
            {t(error, { ns: "errors" })}
          </p>
        )}
        {lines > 0 && (
          <div className="shell-body">
            <Toggle open={open} onToggle={() => setToggled(!open)}>
              {t("shellOutput", { count: lines, n: formatNumber(lines) })}
            </Toggle>
            {open && (
              <pre className={`cmd cmd-wrap shell-out${reveal}`}>{output}</pre>
            )}
            {open && fin?.outputTruncated && (
              <div className={`tsrc${reveal}`}>{t("rawTruncated")}</div>
            )}
          </div>
        )}
        {fin && lines === 0 && (
          <div className="shell-body tsrc">{t("shellNoOutput")}</div>
        )}
      </div>
      {!Number.isNaN(start) && (
        <div className="u-meta">{formatTime(new Date(start))}</div>
      )}
    </div>
  );
}

// RawRowView is a provider message nobody maps yet: the provider's name for
// it, the message itself on demand.
function RawRowView({ row }: { row: RawRow }) {
  const [open, setOpen] = useState(false);
  return (
    <div className={row.nested ? "trow nested" : "trow"} data-testid={row.key}>
      <TraceIcon spin={false} name="box" />
      <div className="ttext">
        <Toggle open={open} onToggle={() => setOpen(!open)}>
          <RawHead row={row} />
        </Toggle>
        {open && <RawBlock value={row.raw} truncated={row.rawTruncated} />}
      </div>
    </div>
  );
}

// RawHead is the provider's name for a message nobody maps yet.
function RawHead({ row }: { row: RawRow }) {
  const { t } = useTranslation("timeline");
  return (
    <>
      <Verb text={t("passthrough")} followed />
      <span className="mono">{row.name}</span>
    </>
  );
}

// TaskRowView is a subagent or background task without a tool row to sit on
// here: what it was asked and how it ended. As on a call's row (ToolSummary),
// only a background task says that it still runs.
function TaskRowView({
  row,
  live,
  sessionId,
}: {
  row: TaskRow;
  live: boolean;
  sessionId?: string;
}) {
  if (isWorkflow(row)) {
    return <WorkflowRowView row={row} live={live} sessionId={sessionId} />;
  }
  return <PlainTaskRowView row={row} live={live} sessionId={sessionId} />;
}

function PlainTaskRowView({
  row,
  live,
  sessionId,
}: {
  row: TaskRow;
  live: boolean;
  sessionId?: string;
}) {
  const { t } = useTranslation("timeline");
  const { stop, error } = useTaskStop(
    row,
    live,
    row.description ?? t("taskBackground"),
    sessionId,
  );
  const head = <TaskHead row={row} />;
  return (
    <div
      className={row.nested ? "trow nested" : "trow"}
      data-testid={row.key}
      title={row.summary}
    >
      <TraceIcon spin={live && rowRunning(row)} name="agent" />
      {error ? (
        <div className="ttext">
          {head}
          {error}
        </div>
      ) : (
        <span className="ttext">{head}</span>
      )}
      {(row.status || taskRuns(row)) && (
        <Summary tone={rowFailed(row) ? "bad" : undefined}>
          {row.status ? t(`taskStatus.${row.status}`) : t("taskRunning")}
        </Summary>
      )}
      {stop}
    </div>
  );
}

// NoteRowView is a subagent's text under its row, wrapped in full.
function NoteRowView({ row }: { row: NoteRow }) {
  return (
    <div className="trow nested" data-testid={row.key}>
      <TraceIcon spin={false} name="agent" />
      <span className="ttext note">{row.text}</span>
    </div>
  );
}

// The height a clamped thought shows. Must match the CSS max-height of
// .thought-clamp.
export const THOUGHT_CAP_PX = 96;
// How far over the cap a thought still shows whole, one line: the fade would
// grey two lines to hide less than one (five lines are 97.5px).
export const THOUGHT_SLACK_PX = 20;

// ThoughtRowView is the agent's thinking on the row, clamped when it is long.
// Memoized: the fold hands out a new row object only when the row changed, so
// an open group does not parse every thought's Markdown again on each event.
const ThoughtRowView = memo(function ThoughtRowView({
  row,
}: {
  row: ThoughtRow;
}) {
  const { t } = useTranslation("timeline");
  const ref = useRef<HTMLDivElement>(null);
  const [overflowing, setOverflowing] = useState(false);
  const [open, setOpen] = useState(false);
  // Measured again when the element's size changes: a new width, or the
  // session view shown again. Hidden (display: none) it has no height, which
  // says nothing: the last measure stays.
  useLayoutEffect(() => {
    const el = ref.current;
    if (!el) return;
    const measure = () => {
      // The full height also while the thought is clamped.
      const height = el.scrollHeight;
      if (height === 0) return;
      setOverflowing(height > THOUGHT_CAP_PX + THOUGHT_SLACK_PX);
    };
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(measure);
    ro.observe(el);
    return () => ro.disconnect();
  }, [row.text]);
  const clamped = overflowing && !open;
  return (
    <div className="trow" data-testid={row.key}>
      <TraceIcon spin={false} name="info" />
      <div className="ttext">
        <div
          ref={ref}
          className={
            clamped ? "answer thought thought-clamp" : "answer thought"
          }
        >
          <Markdown text={row.text} />
        </div>
        {row.truncated && !clamped && (
          <div className="thought-note">{t("thoughtTruncated")}</div>
        )}
        {overflowing && (
          <button
            type="button"
            className="thought-more"
            aria-expanded={open}
            onClick={() => setOpen((v) => !v)}
          >
            {open ? t("thoughtLess") : t("thoughtMore")}
          </button>
        )}
      </div>
    </div>
  );
});

function TaskHead({ row }: { row: TaskRow }) {
  const { t } = useTranslation("timeline");
  if (isWorkflow(row)) return <WorkflowHead task={row} />;
  return (
    <>
      <Verb
        text={row.background ? t("taskBackground") : t("verbs.subagent")}
        followed={!!row.description}
      />
      {row.description && <span>{row.description}</span>}
    </>
  );
}

function Row({
  row,
  live,
  sessionId,
}: {
  row: ActivityRow;
  live: boolean;
  sessionId?: string;
}) {
  switch (row.type) {
    case "raw":
      return <RawRowView row={row} />;
    case "task":
      return <TaskRowView row={row} live={live} sessionId={sessionId} />;
    case "tool":
      return <ToolRowView row={row} live={live} sessionId={sessionId} />;
    case "note":
      return <NoteRowView row={row} />;
    case "thought":
      return <ThoughtRowView row={row} />;
  }
}

// rowRunning: the row's work goes on: a call that has not returned, its
// background task, a task without an end. Ambient tasks are
// not activity (the SDK asks hosts to keep them out of activity indicators).
function rowRunning(row: ActivityRow): boolean {
  switch (row.type) {
    case "raw":
    case "note":
    case "thought":
      return false;
    case "task":
      return !row.ambient && row.status === undefined;
    case "tool":
      return !row.finished || taskRuns(row.task);
  }
}

// rowStep: the row counts as a step of its group; an ambient task's own row,
// a subagent's text and a thought do not.
function rowStep(row: ActivityRow): boolean {
  return !(
    (row.type === "task" && row.ambient) ||
    row.type === "note" ||
    row.type === "thought"
  );
}

// lateRows are a group's rows whose work goes on after their turn ended: a
// background task without an end, and the calls under it, at any depth,
// that have not returned. A call cut off with its turn runs no more.
function lateRows(rows: ActivityRow[]): Set<ActivityRow> {
  const late = new Set<ActivityRow>();
  const going = new Set<string>();
  for (const r of rows) {
    if (r.type === "task") {
      if (taskRuns(r)) late.add(r);
      continue;
    }
    if (r.type !== "tool") continue;
    const own = taskRuns(r.task);
    const under = !r.finished && r.parent !== undefined && going.has(r.parent);
    if (own || under) {
      late.add(r);
      going.add(r.toolId);
    }
  }
  return late;
}

// rowFailed is a step whose row shows a failure, the one rule for the row's
// tone and the folded line's count, so a failure is never hidden in a closed
// group. A call the owner denied
// did not fail. A command that ran and exited non-zero is the agent's business
// (an existence check, a grep without a match), not a failure the owner must
// see; the owner's own shell says its exit code itself.
function rowFailed(row: ActivityRow): boolean {
  switch (row.type) {
    case "raw":
    case "note":
    case "thought":
      return false;
    case "task":
      return row.status === "failed";
    case "tool": {
      const fin = row.finished;
      if (!fin) return false;
      const r = fin.result ?? {};
      const exited = r.exitCode !== undefined && r.exitCode !== 0;
      return (
        (fin.status === "error" && !exited) ||
        row.task?.status === "failed" ||
        (r.testsFailed !== undefined && r.testsFailed > 0)
      );
    }
  }
}

// StepHead is one step as its row starts: verb and target, running or done.
function StepHead({ row }: { row: ActivityRow }) {
  switch (row.type) {
    case "tool":
      return <ToolHead row={row} running={!row.finished} plain />;
    case "raw":
      return <RawHead row={row} />;
    case "task":
      return <TaskHead row={row} />;
    case "note":
      return <span>{row.text}</span>;
    case "thought":
      // Never a step: currentStep does not pick it.
      return null;
  }
}

// currentStep is what the running group shows on its line: the latest call
// still running, else its latest step.
function currentStep(rows: ActivityRow[]): ActivityRow | undefined {
  for (let i = rows.length - 1; i >= 0; i--) {
    const r = rows[i];
    if (r.type === "tool" && !r.finished) return r;
  }
  for (let i = rows.length - 1; i >= 0; i--) {
    if (rowStep(rows[i])) return rows[i];
  }
  return undefined;
}

// agentProgress: the step is a running subagent call, or a call under one:
// that subagent (the topmost) and its latest step at any depth, the running
// call if there is one. Between its own calls a subagent thinks or writes,
// for minutes at times; its name alone then reads as a hang.
function agentProgress(
  rows: ActivityRow[],
  step: ActivityRow | undefined,
): { agent: ToolRow; inner?: ActivityRow } | undefined {
  if (step?.type !== "tool") return undefined;
  const calls = new Map<string, ToolRow>();
  for (const r of rows) if (r.type === "tool") calls.set(r.toolId, r);
  let agent: ToolRow | undefined;
  for (let r: ToolRow | undefined = step; r;) {
    if (knownKind(r.kind) === "subagent" && !r.finished) agent = r;
    r = r.parent !== undefined ? calls.get(r.parent) : undefined;
  }
  if (agent === undefined) return undefined;
  const under = (r: ActivityRow): boolean => {
    if (r.type !== "tool") return false;
    for (let p = r.parent; p !== undefined; p = calls.get(p)?.parent) {
      if (p === agent.toolId) return true;
    }
    return false;
  };
  let inner: ActivityRow | undefined;
  for (let i = rows.length - 1; i >= 0; i--) {
    const r = rows[i];
    if (!under(r) || !rowStep(r)) continue;
    if (r.type === "tool" && !r.finished) return { agent, inner: r };
    inner ??= r;
  }
  return { agent, inner };
}

// AgentStep is a running subagent on the live line: its name, its latest
// step and how many calls it made ("Subagent X › Editing a.go · 54 tool
// uses"). Short of room, the step gives way first; on a phone only the step is
// left: it says what runs.
function AgentStep({ agent, inner }: { agent: ToolRow; inner?: ActivityRow }) {
  const { t } = useTranslation("timeline");
  const uses = agent.task?.usage?.toolUses;
  return (
    <span className={inner ? "fold-step agent stepped" : "fold-step agent"}>
      <span className="fold-sep">{t("separator")}</span>
      <span className="agent-name">
        <StepHead row={agent} />
      </span>
      {inner && (
        <>
          <span className="fold-sep in">{t("stepIn")}</span>
          <span className="agent-inner">
            <StepHead row={inner} />
          </span>
        </>
      )}
      {uses !== undefined && uses > 0 && (
        <span className="fold-sep uses">
          {t("separator") +
            t("taskToolUses", { count: uses, n: formatNumber(uses) })}
        </span>
      )}
    </span>
  );
}

// agentLine is a group's live line while a subagent runs in it, for an
// indicator below the group; undefined while none does.
export function agentLine(rows: ActivityRow[], startedAt?: string) {
  const agent = agentProgress(rows, currentStep(rows));
  if (agent === undefined) return undefined;
  return (
    <div className="fold">
      <div className="fold-line fold-head live">
        <WorkingDots />
        <span className="fold-label">
          <RunningClock startedAt={startedAt} />
        </span>
        <AgentStep agent={agent.agent} inner={agent.inner} />
      </div>
    </div>
  );
}

// RunningClock is "Working for 2m 14s" counting from turn.started (from now
// without it).
export function RunningClock({ startedAt }: { startedAt?: string }) {
  const { t } = useTranslation("timeline");
  const duration = useFormatDuration();
  const now = useNow();
  const start = startedAt ? Date.parse(startedAt) : now;
  return <>{t("working", { duration: duration(now - start) })}</>;
}

// Clock is the running clock, or "Worked for 2m 14s" with the outcome once
// the turn is over.
function Clock({ fold }: { fold: FoldItem }) {
  const { t } = useTranslation("timeline");
  const duration = useFormatDuration();
  if (fold.running) return <RunningClock startedAt={fold.startedAt} />;
  if (fold.durationMs === undefined) return <>{t("activity")}</>;
  const label = t("worked", { duration: duration(fold.durationMs) });
  const outcome =
    fold.outcome && fold.outcome !== "completed"
      ? t(`outcome.${fold.outcome}`)
      : null;
  return <>{outcome ? label + t("separator") + outcome : label}</>;
}

// FoldLine is a group's one line. live: the group is the running turn's
// last item, the one live indication of the turn, with the clock and the
// current step (or "Thinking…"), one line whatever arrives. Any
// other group reads as finished, its size, and quietly says how many of its
// steps still run, after its turn too (late); an ended turn's latest group
// has the clock and its size. Failures are counted among its steps only.
function FoldLine({
  fold,
  live,
  thinking,
  late,
}: {
  fold: FoldItem;
  live: boolean;
  thinking?: Thinking;
  late?: Set<ActivityRow>;
}) {
  const { t } = useTranslation("timeline");
  const counted = fold.rows.filter(rowStep);
  const n = counted.length;
  const failed = counted.filter(rowFailed).length;
  const running = late ? late.size : fold.rows.filter(rowRunning).length;
  const step = live ? currentStep(fold.rows) : undefined;
  const agent = live ? agentProgress(fold.rows, step) : undefined;
  const showThinking =
    live &&
    thinking !== undefined &&
    !(step?.type === "tool" && !step.finished);
  const steps =
    n > 0 ? t("steps", { count: n, n: formatNumber(n) }) : t("activity");
  const clock = live || (fold.latest && !fold.running);
  return (
    <>
      {live && <WorkingDots />}
      <span className="fold-label">
        {clock ? <Clock fold={fold} /> : steps}
        {clock && !live && n > 0 && t("separator") + steps}
      </span>
      {!live && running > 0 && (
        <span className="fold-running">
          {t("separator")}
          {t("stepsRunning", { count: running, n: formatNumber(running) })}
        </span>
      )}
      {live && !showThinking && agent ? (
        <AgentStep agent={agent.agent} inner={agent.inner} />
      ) : (
        live &&
        (showThinking || step) && (
          <span className="fold-step">
            {t("separator")}
            {showThinking ? (
              <Verb text={t("thinkingNow")} followed={false} />
            ) : (
              step && <StepHead row={step} />
            )}
          </span>
        )
      )}
      {failed > 0 && (
        <span className="fold-failed">
          {t("separator")}
          <span className="bad">
            {t("stepsFailed", { count: failed, n: formatNumber(failed) })}
          </span>
        </span>
      )}
    </>
  );
}

// TurnCause is the line above a turn the agent began by itself: what fired
// it (a wake-up, a scheduled prompt) and when that was due, else that it
// continued on its own (a background task ended).
export function TurnCause({
  trigger,
  scheduledFor,
}: {
  trigger?: TurnTrigger;
  scheduledFor?: string;
}) {
  const { t } = useTranslation("timeline");
  // Enum values may grow: one this build does not know says no more.
  if (trigger === undefined || !TURN_TRIGGER_VALUES.includes(trigger)) {
    return <>{t("selfStarted")}</>;
  }
  const due = scheduledFor !== undefined ? Date.parse(scheduledFor) : NaN;
  return (
    <>
      {t(`triggered.${trigger}`)}
      {!Number.isNaN(due) &&
        t("separator") + t("triggeredAt", { time: formatWhen(due) })}
    </>
  );
}

// ActivityFold is a group of a turn's activity: folded on one line while the
// turn runs and after it ended, opened only by the owner. Their choice holds
// as steps arrive.
export function ActivityFold({
  fold,
  sessionId,
  taskStop = false,
  readOnly = false,
  live = false,
  thinking,
}: {
  fold: FoldItem;
  sessionId: string;
  // The session's agent stops one task by its id now (turn.interrupt
  // taskId; taskStoppable on its capabilities and the turn's state).
  taskStop?: boolean;
  // Only looked at: no stop of the owner's command.
  readOnly?: boolean;
  live?: boolean;
  thinking?: Thinking;
}) {
  const [open, setOpen] = useState(false);
  // One of its rows is asked for (a unit's line in the sidebar): it opens,
  // once per ask, and the owner may fold it again.
  const ask = useRevealAsk();
  const askKey = ask ? revealKey(ask) : undefined;
  const asked = askKey !== undefined && fold.rows.some((r) => r.key === askKey);
  const [askSeen, setAskSeen] = useState<number | undefined>(undefined);
  if (asked && ask !== undefined && askSeen !== ask.n) {
    setAskSeen(ask.n);
    setOpen(true);
  }
  const stopIn = taskStop ? sessionId : undefined;
  // The owner's own command: on the user's side, never folded away.
  const shell = fold.rows.length === 1 ? fold.rows[0] : undefined;
  if (shell?.type === "tool" && shell.origin === "user") {
    return (
      <UserShellRow
        row={shell}
        itemKey={fold.key}
        sessionId={sessionId}
        readOnly={readOnly}
      />
    );
  }
  const hasRows = fold.rows.length > 0;
  // An ended turn's group: only work that outlived the turn runs.
  const late = fold.running ? undefined : lateRows(fold.rows);
  const note = fold.selfStarted && (
    <div className="fold-note">
      <TurnCause trigger={fold.trigger} scheduledFor={fold.scheduledFor} />
    </div>
  );
  // A turn the agent began opens its group before any row: until a row, the
  // live clock or its end gives it a line, the note stands alone.
  if (!hasRows && !live && (fold.running || !fold.latest) && note) {
    return (
      <div className="fold" data-testid={fold.key}>
        {note}
      </div>
    );
  }
  return (
    <div className="fold" data-testid={fold.key}>
      {note}
      <button
        className={live ? "fold-btn fold-head live" : "fold-btn fold-head"}
        type="button"
        aria-expanded={hasRows ? open : undefined}
        disabled={!hasRows}
        onClick={() => setOpen(!open)}
      >
        <FoldLine fold={fold} live={live} thinking={thinking} late={late} />
        {hasRows && <span className="chev" />}
      </button>
      <Roll open={open && hasRows}>
        {() => (
          <div className="fold-body">
            {fold.rows.map((row) => (
              <Row
                key={row.key}
                row={row}
                live={late ? late.has(row) : fold.running}
                sessionId={stopIn}
              />
            ))}
          </div>
        )}
      </Roll>
    </div>
  );
}
