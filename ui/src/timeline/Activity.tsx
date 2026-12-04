import { useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";

import { errorCode, interruptTurn } from "../api";
import type { ErrorCode } from "../api/types.gen";
import { TOOL_KIND_VALUES, type ToolKind } from "../contract/events.gen";
import { formatCompact, formatNumber, formatTime } from "../i18n/format";
import { Icon, type IconName } from "../shell/Icon";
import {
  type ActivityRow,
  type FoldItem,
  type GateRow,
  type NoteRow,
  type RawRow,
  type TaskRow,
  taskRuns,
  type Thinking,
  type ThoughtRow,
  type ToolRow,
} from "./fold";
import { Markdown } from "./Markdown";
import { useFormatDuration, useNow } from "./time";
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

// Lines is "+18 −4"; a zero removal is left out unless always is set.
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
  if (fin.status === "denied") {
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
  if (r.added !== undefined || r.removed !== undefined) {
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
  if (r.exitCode !== undefined && r.exitCode !== 0) {
    return (
      <Summary tone={fact()}>
        {t("exitCode", { code: formatNumber(r.exitCode) })}
      </Summary>
    );
  }
  if (failed) {
    return <Summary tone="bad">{t("toolFailed")}</Summary>;
  }
  return null;
}

// toolHasTarget: ToolTarget shows something for the row. The todo list has
// no target, its verb says it all.
function toolHasTarget(row: ToolRow): boolean {
  return knownKind(row.kind) !== "todo";
}

// ToolTarget is what the tool works on: the path, command, pattern, URL, or
// for agents and tools without one, their name.
export function ToolTarget({ row }: { row: ToolRow }) {
  const { t } = useTranslation("timeline");
  if (!toolHasTarget(row)) return null;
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
function RawBlock({
  label,
  value,
  truncated,
}: {
  label?: string;
  value: unknown;
  truncated?: boolean;
}) {
  const { t } = useTranslation("timeline");
  return (
    <>
      {label && <div className="verb">{label}</div>}
      <pre className="cmd">{rawText(value)}</pre>
      {truncated && <div className="tsrc">{t("rawTruncated")}</div>}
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

// ToolHead is a call's verb, running or done, and its target.
function ToolHead({ row, running }: { row: ToolRow; running: boolean }) {
  const verb = useToolVerb();
  return (
    <>
      <Verb text={verb(row, running)} followed={toolHasTarget(row)} />
      <ToolTarget row={row} />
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

function ToolRowView({ row, live }: { row: ToolRow; live: boolean }) {
  const [open, setOpen] = useState(false);
  // The verb says whether the call returned; the spinner whether its work,
  // a background task's included, goes on.
  const running = live && !row.finished;
  const spin = live && rowRunning(row);
  const kind = knownKind(row.kind);
  const fin = row.finished;
  // A tool the adapter does not know: name, input and result, collapsible.
  const generic =
    kind === "other" &&
    (row.input !== undefined ||
      fin?.rawResult !== undefined ||
      fin?.output !== undefined);
  // A command: the row's line cuts it, the whole of it opens below, wrapped.
  const command = kind === "bash" && row.command !== undefined;
  const head = <ToolHead row={row} running={running} />;
  return (
    <div
      className={row.nested ? "trow nested" : "trow"}
      data-testid={row.key}
      title={row.task?.summary}
    >
      <TraceIcon spin={spin} name={kindIcons[kind]} />
      {generic || command ? (
        <div className="ttext">
          <Toggle open={open} onToggle={() => setOpen(!open)}>
            {head}
          </Toggle>
          {open &&
            (generic ? (
              <UnknownToolDetails row={row} />
            ) : (
              <pre className="cmd cmd-wrap">{row.command}</pre>
            ))}
        </div>
      ) : (
        <span className="ttext">{head}</span>
      )}
      {running && row.startedAt !== undefined ? (
        <ToolElapsed startedAt={row.startedAt} />
      ) : (
        <ToolSummary row={row} />
      )}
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

// ShellStatus is how the owner's command ended, when it did not end well: the
// exit code, killed, failed.
function ShellStatus({ row }: { row: ToolRow }) {
  const { t } = useTranslation("timeline");
  const fin = row.finished;
  if (!fin) return null;
  const code = fin.result?.exitCode;
  if (fin.status === "interrupted") {
    return <Summary tone="bad">{t("shellKilled")}</Summary>;
  }
  if (code !== undefined && code !== 0) {
    return (
      <Summary tone="bad">
        {t("shellExit", { code: formatNumber(code) })}
      </Summary>
    );
  }
  if (fin.status === "error") {
    return <Summary tone="bad">{t("shellFailed")}</Summary>;
  }
  return null;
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
// here.
export function UserShellRow({
  row,
  itemKey,
  sessionId,
}: {
  row: ToolRow;
  itemKey: string;
  sessionId: string;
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
          {live && (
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
            {open && <pre className="cmd cmd-wrap shell-out">{output}</pre>}
            {open && fin?.outputTruncated && (
              <div className="tsrc">{t("rawTruncated")}</div>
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

// GateHead is a check's state and its repo.
function GateHead({ row }: { row: GateRow }) {
  const { t } = useTranslation("timeline");
  return (
    <>
      <Verb
        text={
          row.state === "queued"
            ? t("gateWaiting")
            : t(row.state === "finished" ? "gateRan" : "gateRunning")
        }
        followed={!!row.repo}
      />
      {row.repo && <span className="mono">{row.repo}</span>}
    </>
  );
}

function GateRowView({ row, live }: { row: GateRow; live: boolean }) {
  const { t } = useTranslation("timeline");
  const duration = useFormatDuration();
  const running = live && row.state === "started";
  if (row.state === "queued") {
    return (
      <div className="trow" data-testid={row.key}>
        <TraceIcon spin={false} name="clock" />
        <span className="ttext">
          <GateHead row={row} />
        </span>
        {row.position !== undefined && (
          <Summary>
            {row.aheadRepo
              ? t("gatePositionAfter", {
                  n: formatNumber(row.position),
                  repo: row.aheadRepo,
                })
              : t("gatePosition", { n: formatNumber(row.position) })}
          </Summary>
        )}
      </div>
    );
  }
  const done = row.state === "finished";
  const failed = rowFailed(row);
  return (
    <div className="trow" data-testid={row.key}>
      <TraceIcon spin={running} name="shield" />
      <span className="ttext">
        <GateHead row={row} />
      </span>
      {done && (
        <Summary tone={failed ? "bad" : "ok"}>
          {t(failed ? "gateFailed" : "gatePassed")}
          {row.durationMs !== undefined &&
            t("separator") + duration(row.durationMs)}
        </Summary>
      )}
    </div>
  );
}

// TaskRowView is a subagent or background task without a tool row to sit on
// here: what it was asked and how it ended. As on a call's row (ToolSummary),
// only a background task says that it still runs.
function TaskRowView({ row, live }: { row: TaskRow; live: boolean }) {
  const { t } = useTranslation("timeline");
  return (
    <div
      className={row.nested ? "trow nested" : "trow"}
      data-testid={row.key}
      title={row.summary}
    >
      <TraceIcon spin={live && rowRunning(row)} name="agent" />
      <span className="ttext">
        <TaskHead row={row} />
      </span>
      {(row.status || taskRuns(row)) && (
        <Summary tone={rowFailed(row) ? "bad" : undefined}>
          {row.status ? t(`taskStatus.${row.status}`) : t("taskRunning")}
        </Summary>
      )}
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

// ThoughtRowView is the agent's thinking: its first line on the row, the
// whole of it on demand.
function ThoughtRowView({ row }: { row: ThoughtRow }) {
  const [open, setOpen] = useState(false);
  return (
    <div className={row.nested ? "trow nested" : "trow"} data-testid={row.key}>
      <TraceIcon spin={false} name="info" />
      <div className="ttext">
        <Toggle open={open} onToggle={() => setOpen(!open)}>
          <ThoughtHead row={row} open={open} />
        </Toggle>
        {open && (
          <div className="answer thought">
            <Markdown text={row.text} />
          </div>
        )}
      </div>
    </div>
  );
}

// thoughtExcerpt is the thinking's first non-empty line as plain text: its
// heading, list or quote markers, emphasis and backticks taken off.
function thoughtExcerpt(text: string): string {
  let line =
    text
      .split("\n")
      .find((l) => l.trim() !== "")
      ?.trim() ?? "";
  for (let prev = ""; prev !== line;) {
    prev = line;
    line = line.replace(/^(?:#+|[-*>])\s+/, "");
  }
  return line
    .replace(/\*\*(.+?)\*\*/g, "$1")
    .replace(/__(.+?)__/g, "$1")
    .replace(/\*(\S(?:.*?\S)?)\*/g, "$1")
    .replace(/(^|\W)_(\S(?:.*?\S)?)_(?=\W|$)/g, "$1$2")
    .replace(/`/g, "");
}

// ThoughtHead is "Thought" and, folded, the thinking's first line; open, the
// text below shows that line.
function ThoughtHead({ row, open }: { row: ThoughtRow; open: boolean }) {
  const { t } = useTranslation("timeline");
  if (open) return <Verb text={t("thought")} followed={false} />;
  return (
    <>
      <Verb text={t("thought")} followed />
      <span>{thoughtExcerpt(row.text)}</span>
    </>
  );
}

function TaskHead({ row }: { row: TaskRow }) {
  const { t } = useTranslation("timeline");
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

function Row({ row, live }: { row: ActivityRow; live: boolean }) {
  switch (row.type) {
    case "gate":
      return <GateRowView row={row} live={live} />;
    case "raw":
      return <RawRowView row={row} />;
    case "task":
      return <TaskRowView row={row} live={live} />;
    case "tool":
      return <ToolRowView row={row} live={live} />;
    case "note":
      return <NoteRowView row={row} />;
    case "thought":
      return <ThoughtRowView row={row} />;
  }
}

// rowRunning: the row's work goes on: a call that has not returned, its
// background task, a check run, a task without an end. Ambient tasks are
// not activity (the SDK asks hosts to keep them out of activity indicators).
function rowRunning(row: ActivityRow): boolean {
  switch (row.type) {
    case "gate":
      return row.state !== "finished";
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
// group. A finished check failed unless it exited 0; a call the owner denied
// did not fail.
function rowFailed(row: ActivityRow): boolean {
  switch (row.type) {
    case "gate":
      return row.state === "finished" && row.exitCode !== 0;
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
      return (
        fin.status === "error" ||
        row.task?.status === "failed" ||
        (r.testsFailed !== undefined && r.testsFailed > 0) ||
        (r.exitCode !== undefined && r.exitCode !== 0)
      );
    }
  }
}

// StepHead is one step as its row starts: verb and target, running or done.
function StepHead({ row }: { row: ActivityRow }) {
  switch (row.type) {
    case "tool":
      return <ToolHead row={row} running={!row.finished} />;
    case "gate":
      return <GateHead row={row} />;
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

// ThinkingTokens is the running turn's thinking estimate, compact ("↓ 1.8K
// tokens"); the exact count is on hover.
export function ThinkingTokens({
  tokens,
  className,
}: {
  tokens: number;
  className?: string;
}) {
  const { t } = useTranslation("timeline");
  const full = t("thinkingTokensTitle", {
    count: tokens,
    n: formatNumber(tokens),
  });
  return (
    <span
      className={className ? `thinking-tokens ${className}` : "thinking-tokens"}
      title={full}
    >
      {t("thinkingTokens", { count: tokens, n: formatCompact(tokens) })}
    </span>
  );
}

// FoldLine is a group's one line. live: the group is the running turn's
// last item, the one live indication of the turn, with the clock and the
// current step (or the thinking estimate), one line whatever arrives. Any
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
      {live && (showThinking || step) && (
        <span className="fold-step">
          {t("separator")}
          {showThinking ? (
            <>
              <Verb
                text={t("thinkingNow")}
                followed={thinking.tokens !== undefined}
              />
              {thinking.tokens !== undefined && (
                <ThinkingTokens tokens={thinking.tokens} />
              )}
            </>
          ) : (
            step && <StepHead row={step} />
          )}
        </span>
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

// ActivityFold is a group of a turn's activity: folded on one line while the
// turn runs and after it ended, opened only by the owner. Their choice holds
// as steps arrive.
export function ActivityFold({
  fold,
  sessionId,
  live = false,
  thinking,
}: {
  fold: FoldItem;
  sessionId: string;
  live?: boolean;
  thinking?: Thinking;
}) {
  const { t } = useTranslation("timeline");
  const [open, setOpen] = useState(false);
  // The owner's own command: on the user's side, never folded away.
  const shell = fold.rows.length === 1 ? fold.rows[0] : undefined;
  if (shell?.type === "tool" && shell.origin === "user") {
    return (
      <UserShellRow row={shell} itemKey={fold.key} sessionId={sessionId} />
    );
  }
  const hasRows = fold.rows.length > 0;
  // An ended turn's group: only work that outlived the turn runs.
  const late = fold.running ? undefined : lateRows(fold.rows);
  const note = fold.selfStarted && (
    <div className="fold-note">{t("selfStarted")}</div>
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
      {open && hasRows && (
        <div className="fold-body">
          {fold.rows.map((row) => (
            <Row
              key={row.key}
              row={row}
              live={late ? late.has(row) : fold.running}
            />
          ))}
        </div>
      )}
    </div>
  );
}
