import type { TFunction } from "i18next";
import { useContext } from "react";
import { useTranslation } from "react-i18next";

import { modeKeys } from "../composer/modes";
import { formatDateTime, formatNumber, formatTime } from "../i18n/format";
import { Icon } from "../shell/Icon";
import {
  agentLine,
  Lines,
  RunningClock,
  toolHasTarget,
  ToolTarget,
  useToolVerb,
  waitText,
} from "./Activity";
import { AttachmentThumbs } from "./Attachments";
import type {
  ActivityRow,
  ChildReportedItem,
  ChildStartedItem,
  FilesItem,
  NoticeItem,
  ResumedItem,
  TextItem,
  Thinking,
  TodoListItem,
  ToolRow,
  UserItem,
} from "./fold";
import { CopyButton, Markdown } from "./Markdown";
import { OpenDiff } from "./OpenDiff";
import { SessionLink } from "./SessionLink";
import { SpeakButton } from "./SpeakButton";
import { markdownToSpeech } from "./speech";
import { SpecCard } from "./SpecCard";
import { usePacedText } from "./usePacedText";
import { WorkingDots } from "./WorkingDots";

export function UserMessage({
  item,
  sessionId,
}: {
  item: UserItem;
  // Where the images are read from; absent for a session not yet created.
  sessionId?: string;
}) {
  const { t } = useTranslation("timeline");
  const from =
    item.origin === "parent_session"
      ? t("fromParent")
      : item.origin === "child_report"
        ? t("fromChild")
        : item.origin === "peer_session"
          ? t("fromPeer")
          : item.origin === "handoff"
            ? t("fromHandoff")
            : item.origin === "chat"
              ? t("fromChat")
              : null;
  // A build from a spec may send no text: no bubble, the
  // spec card (or a line saying the building started) stands for it.
  const bare = from === null && item.text === "";
  return (
    <div className="u-msg">
      {bare && !item.spec && <div className="u-from">{t("buildStarted")}</div>}
      {from && (
        <div className="u-from">
          {item.fromSession !== undefined ? (
            <SessionLink id={item.fromSession}>{from}</SessionLink>
          ) : (
            from
          )}
        </div>
      )}
      {item.spec && <SpecCard spec={item.spec} />}
      {from !== null ? (
        <div className="bubble answer report-body">
          <Markdown text={item.text} />
        </div>
      ) : (
        !bare && <div className="bubble">{item.text}</div>
      )}
      {item.attachments && item.attachments.length > 0 && (
        <AttachmentThumbs
          // An echo's images are not uploaded yet: names only.
          sessionId={item.key.startsWith("echo:") ? undefined : sessionId}
          attachments={item.attachments}
        />
      )}
      <div className="u-meta">
        <span>{formatTime(new Date(item.ts))}</span>
        {item.text !== "" && (
          <CopyButton text={item.text} label={t("copyMessage")} message />
        )}
      </div>
    </div>
  );
}

export function ChildStartedCard({ item }: { item: ChildStartedItem }) {
  const { t } = useTranslation("timeline");
  const sub = [
    ...(item.mode in modeKeys
      ? [t(modeKeys[item.mode].label, { ns: "composer" })]
      : []),
    ...item.repos,
  ];
  const label =
    item.kind === "spec"
      ? t("childStartedSpec")
      : item.kind === "build"
        ? t("childStartedBuild")
        : t("childStarted");
  // Label and title share the first line (the title shortens); mode and
  // repos follow on it when they fit, else on a line of their own, each
  // part whole.
  return (
    <div className="card">
      <div className="card-h child-h">
        <span className="child-lead">
          <span className="child-label">{label}</span>
          <SessionLink id={item.session} className="card-title" listedOnly>
            {item.title}
          </SessionLink>
        </span>
        {sub.length > 0 && (
          <span className="card-sub">
            {sub.map((s, i) => (
              <span key={i}>
                {i > 0 && t("separator")}
                <span className="child-part">{s}</span>
              </span>
            ))}
          </span>
        )}
      </div>
    </div>
  );
}

const outcomeClass = {
  done: "st-done",
  failed: "st-failed",
  needs_user: "st-approval",
} as const satisfies Record<ChildReportedItem["outcome"], string>;

export function ChildReportedCard({ item }: { item: ChildReportedItem }) {
  const { t } = useTranslation("timeline");
  // The outcome comes from the log: an unknown one gets no colour.
  const cls: string | undefined = outcomeClass[item.outcome];
  return (
    <div className="card">
      <div className="card-h">
        <span className={cls ? `status ${cls}` : "status"}>
          {item.outcome === "done"
            ? t("reportOutcome.done")
            : item.outcome === "failed"
              ? t("reportOutcome.failed")
              : t("reportOutcome.needs_user")}
        </span>
        <span>{item.peer ? t("peerReplied") : t("childReported")}</span>
        <SessionLink
          id={item.session}
          className="card-title"
          listedOnly={!item.peer}
        >
          {item.title ?? (item.peer ? t("otherSession") : t("startedSession"))}
        </SessionLink>
      </div>
      {item.summary !== undefined && item.summary !== "" && (
        <div className="card-b answer report-body">
          <Markdown text={item.summary} />
        </div>
      )}
    </div>
  );
}

export function AssistantText({ item }: { item: TextItem }) {
  const { t } = useTranslation("timeline");
  const answer = (
    <div className={item.live ? "answer live" : "answer"}>
      <Markdown text={usePacedText(item.text, item.live)} />
    </div>
  );
  if (!item.endsTurn || item.ts === undefined) return answer;
  return (
    <div className="a-msg">
      {answer}
      <div className="a-meta">
        <CopyButton text={item.text} label={t("copyAnswer")} message />
        <SpeakButton text={markdownToSpeech(item.text)} />
        <span>{formatTime(new Date(item.ts))}</span>
      </div>
    </div>
  );
}

export function TodoList({ item }: { item: TodoListItem }) {
  const { t } = useTranslation("timeline");
  const done = item.items.filter((i) => i.status === "completed").length;
  return (
    <div className="todo">
      <div className="todo-h">
        <Icon name="list" />
        <span>{t("todos")}</span>
        <span className="n">
          {t("todosDone", {
            done: formatNumber(done),
            total: formatNumber(item.items.length),
          })}
        </span>
      </div>
      <ul>
        {item.items.map((todo, i) => (
          <li
            key={todo.id ?? i}
            className={
              todo.status === "completed"
                ? "done"
                : todo.status === "in_progress"
                  ? "now"
                  : undefined
            }
          >
            <span className="box">
              {todo.status === "completed" && <Icon name="check" />}
            </span>
            {todo.status === "in_progress" && todo.activeText
              ? todo.activeText
              : todo.text}
          </li>
        ))}
      </ul>
    </div>
  );
}

export function FilesCard({ item }: { item: FilesItem }) {
  const { t } = useTranslation("timeline");
  const openDiff = useContext(OpenDiff);
  // The event's totals cover the files its list leaves out; without them the
  // list is the whole turn.
  const added = item.added ?? item.files.reduce((n, f) => n + f.added, 0);
  const removed = item.removed ?? item.files.reduce((n, f) => n + f.removed, 0);
  const count = item.totalFiles ?? item.files.length;
  const head = (
    <>
      <span className="card-title">
        {t("filesChanged", { count, n: formatNumber(count) })}
      </span>
      <span className="card-sub mono">{item.repo}</span>
      {(added !== 0 || removed !== 0) && (
        <span className="counts">
          <Lines added={added} removed={removed} always />
        </span>
      )}
    </>
  );
  // The diffs are the review panel's: the card opens it on its repository.
  return (
    <div className="card">
      <div className="card-h">
        {openDiff ? (
          <button
            className="files-open grow"
            type="button"
            title={t("filesShowDiff")}
            onClick={(e) => openDiff(item.repo, e.currentTarget)}
          >
            {head}
            <Icon name="panelRight" className="files-ic" />
          </button>
        ) : (
          <div className="files-open grow">{head}</div>
        )}
      </div>
    </div>
  );
}

export function ResumedDivider({ item }: { item: ResumedItem }) {
  const { t } = useTranslation("timeline");
  return (
    <div className="divider" role="separator">
      {t("resumedAt", { when: formatDateTime(new Date(item.ts)) })}
    </div>
  );
}

// The limits the agent names, by their text's key. Not the agent's own names:
// the typed t reads a "_opus" suffix as an i18next context.
const rateLimitNames = new Map<
  unknown,
  | "fiveHour"
  | "weekly"
  | "weeklyOpus"
  | "weeklySonnet"
  | "weeklyFable"
  | "credits"
>([
  ["five_hour", "fiveHour"],
  ["seven_day", "weekly"],
  ["seven_day_opus", "weeklyOpus"],
  ["seven_day_sonnet", "weeklySonnet"],
  // Fable's own weekly limit, whatever its name says.
  ["seven_day_overage_included", "weeklyFable"],
  ["overage", "credits"],
]);

// positive reads a notice param, free-form text, as a number above 0.
function positive(value: unknown): number | undefined {
  const n = typeof value === "string" ? Number(value) : NaN;
  return Number.isFinite(n) && n > 0 ? n : undefined;
}

// rateLimitText says which limit, how much is used and when it resets, as far
// as the params tell; undefined when they tell nothing.
function rateLimitText(
  t: TFunction<"timeline">,
  params: NoticeItem["params"],
): string | undefined {
  const name = rateLimitNames.get(params?.rateLimitType);
  const limit = t(`rateLimit.names.${name ?? "unknown"}`);
  const utilization = positive(params?.utilization);
  const used =
    utilization &&
    formatNumber(utilization, { style: "percent", maximumFractionDigits: 0 });
  // Unix seconds; the formatter throws on an invalid Date.
  const resets = new Date((positive(params?.resetsAt) ?? NaN) * 1000);
  const when = Number.isNaN(resets.getTime())
    ? undefined
    : formatDateTime(resets);
  if (used && when) return t("rateLimit.usedResets", { limit, used, when });
  if (used) return t("rateLimit.used", { limit, used });
  if (when) return t("rateLimit.resets", { limit, when });
  return name && t("rateLimit.close", { limit });
}

export function NoticeRow({ item }: { item: NoticeItem }) {
  const { t, i18n } = useTranslation("timeline");
  const key = `notices.${item.code}`;
  // The code comes from the server: an untyped lookup, checked first. (The
  // typed t also reads its "_compacted" suffix as an i18next context.)
  const lookup = t as unknown as (k: string, o?: object) => string;
  const text =
    (item.code === "rate_limit_warning"
      ? rateLimitText(t, item.params)
      : undefined) ??
    (i18n.exists(key, { ns: "timeline" })
      ? lookup(key, item.params)
      : t("noticeUnknown", { code: item.code }));
  return (
    <div className={`resolved note notice notice-${item.level}`}>
      <Icon name="info" />
      <span className="what">{text}</span>
    </div>
  );
}

// WorkingIndicator: bouncing dots, the turn's clock and what the open tool
// does, or, while the agent thinks, "Thinking". The turn's one live
// indication whenever its latest group is not the last item (a text, a card
// below it); rows are then the group's whose call runs: a subagent in it shows
// as on the group's own live line. late: no turn runs, a background task of an earlier turn does;
// lateCount: how many background tasks run, named when known; landing: the
// place of the one that waits to land, said instead.
export function WorkingIndicator({
  tool,
  rows,
  thinking,
  startedAt,
  late = false,
  lateCount = 0,
  landing,
}: {
  tool?: ToolRow;
  rows?: ActivityRow[];
  thinking?: Thinking;
  startedAt?: string;
  late?: boolean;
  lateCount?: number;
  landing?: number;
}) {
  const { t } = useTranslation("timeline");
  const verb = useToolVerb();
  const agent = rows && agentLine(rows, startedAt);
  if (agent) return agent;
  const showThinking = thinking !== undefined && tool === undefined;
  const waits = tool && waitText(t, tool);
  const idle = !late
    ? t("workingNow")
    : landing !== undefined
      ? t("toolLanding", { n: formatNumber(landing) })
      : lateCount > 0
        ? t("workingLateCount", {
            count: lateCount,
            n: formatNumber(lateCount),
          })
        : t("workingLate");
  return (
    <div className="working">
      <WorkingDots />
      <span>
        {startedAt !== undefined && (
          <>
            <RunningClock startedAt={startedAt} />
            {showThinking && t("separator")}
          </>
        )}
        {showThinking ? t("thinkingNow") : startedAt === undefined && idle}
        {tool && (
          <>
            {t("separator")}
            <span className="what">
              {waits !== undefined ? (
                <>
                  {waits}{" "}
                  {tool.description ?? <ToolTarget row={tool} running />}
                </>
              ) : (
                (tool.description ?? (
                  <>
                    {verb(tool, true)}
                    {toolHasTarget(tool, true) && " "}
                    <ToolTarget row={tool} running />
                  </>
                ))
              )}
            </span>
          </>
        )}
      </span>
    </div>
  );
}
