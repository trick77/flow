import {
  useEffect,
  useRef,
  useState,
  type MouseEvent,
  type ReactNode,
} from "react";
import { useTranslation } from "react-i18next";

import {
  ApiError,
  applyChatProposal,
  errorCode,
  getChatProposal,
} from "../api";
import {
  CHAT_PROPOSAL_ACTION_VALUES,
  type ChatProposal,
  type ChatProposalAction,
  type ChatProposalItem,
  type ChatProposalResult,
  type ErrorCode,
} from "../api/types.gen";
import { formatDate, formatNumber } from "../i18n/format";
import { Icon } from "../shell/Icon";
import { ProjectBadge } from "../shell/ProjectBadge";
import { pathForRoute } from "../shell/route";
import { useMinuteClock } from "../sidebar/RelativeTime";
import type { ActivityRow, ToolRow } from "../timeline/fold";
import { useChatState } from "./ChatProvider";

// The chat's one tool that changes anything, and then only on the owner's
// click: propose_action stores a proposal and answers its id. The card reads
// the stored proposal (every item; the tool's text caps them) and applies the
// items left checked.
const PROPOSE_TOOL = "mcp__flow__propose_action";

// What the tool's text says of its proposal: enough for the card's head
// while the stored one loads.
interface ToolProposal {
  key: string;
  proposalId: string;
  action: ChatProposalAction;
  count?: number;
}

const isAction = (s: string): s is ChatProposalAction =>
  (CHAT_PROPOSAL_ACTION_VALUES as readonly string[]).includes(s);

// resultText is the tool's text: the row's output, or the MCP result's text
// blocks when only the structured result came.
function resultText(row: ToolRow): string {
  if (!row.finished) return "";
  if (row.finished.output) return row.finished.output;
  const raw = row.finished.rawResult;
  if (typeof raw === "string") return raw;
  const blocks: unknown = Array.isArray(raw)
    ? raw
    : (raw as { content?: unknown } | null)?.content;
  if (!Array.isArray(blocks)) return "";
  return blocks
    .map((b) => (b as { text?: unknown } | null)?.text)
    .filter((x): x is string => typeof x === "string")
    .join("");
}

// toolProposals are the turn's proposals, in order. The text is JSON with
// its keys sorted (proposalId last), cut in the middle when long: the fields
// are read by pattern, not parsed. An error's plain text names none.
export function toolProposals(rows: readonly ActivityRow[]): ToolProposal[] {
  const out: ToolProposal[] = [];
  for (const row of rows) {
    if (row.type !== "tool" || row.name !== PROPOSE_TOOL) continue;
    if (row.finished?.status !== "ok") continue;
    const text = resultText(row);
    const id = /"proposalId"\s*:\s*"([^"]+)"/.exec(text)?.[1];
    const action = /"action"\s*:\s*"([^"]+)"/.exec(text)?.[1];
    if (!id || !action || !isAction(action)) continue;
    const count = /"count"\s*:\s*(\d+)/.exec(text)?.[1];
    out.push({
      key: row.key,
      proposalId: id,
      action,
      count: count === undefined ? undefined : Number(count),
    });
  }
  return out;
}

const SESSION_ACTIONS = new Set<ChatProposalAction>([
  "archive",
  "settle",
  "unsettle",
  "seen",
  "pin",
  "unpin",
]);

// useSessionLink is a link's way to a session: it opens it and closes the
// panel, as a session id in an answer does.
function useSessionLink(id: string) {
  const chat = useChatState();
  return {
    href: pathForRoute({ view: "session", id }),
    onClick: (e: MouseEvent<HTMLAnchorElement>) => {
      if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) {
        return;
      }
      e.preventDefault();
      chat.setOpen(false);
      chat.links.onSelect(id);
    },
  };
}

// SessionOpen links a session the sidebar lists. While the items are still to be
// chosen the title toggles its box, and the link is an icon at the row's
// end; after the apply the title is the link. A session not listed (archived
// now, or never the sidebar's) links nowhere.
function SessionOpen({
  item,
  icon,
}: {
  item: ChatProposalItem;
  icon: boolean;
}): ReactNode {
  const { t } = useTranslation("chat");
  const chat = useChatState();
  const link = useSessionLink(item.id);
  const listed = chat.links.listed.get(item.id);
  const title = item.title || item.id;
  if (listed === undefined) {
    return icon ? null : <span className="nm">{title}</span>;
  }
  return icon ? (
    <a
      className="fc-prop-open"
      {...link}
      aria-label={t("propOpen", { title })}
      title={t("propOpen", { title })}
    >
      <Icon name="external" />
    </a>
  ) : (
    <a className="nm fc-prop-link" {...link}>
      {title}
    </a>
  );
}

// StartedLink links the session a proposal started, listed yet or not: it is
// brand new, its row may still be on the way. The app shows only listed
// sessions and falls back to another one for the rest, so until the row is
// here the click is the browser's: a fresh load, whose list has the session.
function StartedLink({ id, title }: { id: string; title: string }): ReactNode {
  const chat = useChatState();
  const { href, onClick } = useSessionLink(id);
  return (
    <a
      className="fc-prop-link"
      href={href}
      onClick={chat.links.listed.has(id) ? onClick : undefined}
    >
      {title || id}
    </a>
  );
}

// The codes a start fails with once the project or a repository is gone.
const GONE_CODES = new Set<ErrorCode>(["invalid_request", "not_found"]);

// SessionStart is a session_create proposal's body: the one session to start,
// whole and read-only, and its button. A start that failed or was cut off may
// be clicked again; the server never starts a second session.
function SessionStart({
  proposal,
  item,
  busy,
  error,
  onStart,
}: {
  proposal: ChatProposal;
  item: ChatProposalItem;
  busy: boolean;
  error: ErrorCode | null;
  onStart: () => void;
}): ReactNode {
  const { t } = useTranslation("chat");
  const chat = useChatState();
  const project = chat.projects.find((p) => p.id === item.projectId);
  const repos = (item.repoIds ?? []).map((id) => ({
    id,
    name: project?.repos.find((r) => r.id === id)?.fullName ?? id,
  }));
  const result = proposal.results[0] as ChatProposalResult | undefined;
  let why: string | null = null;
  if (error !== null) why = t(error, { ns: "errors" });
  else if (result?.ok === false && !busy) {
    const code = result.code ?? "internal";
    why = GONE_CODES.has(code) ? t("propGone") : t(code, { ns: "errors" });
  }
  return (
    <>
      <div className="fc-prop-new">
        <div className="nm">{item.title}</div>
        <dl>
          <dt>{t("propProject")}</dt>
          <dd className="pj">
            {project && <ProjectBadge project={project} />}
            <span>{project?.name ?? item.projectId}</span>
          </dd>
          <dt>{t("propRepos")}</dt>
          <dd>
            {repos.length === 0
              ? t("propNoRepo")
              : repos.map((r) => <div key={r.id}>{r.name}</div>)}
          </dd>
        </dl>
        <div className="prompt">{item.prompt}</div>
      </div>
      <div className="fc-prop-foot">
        {result?.ok ? (
          <span className="sum" role="status">
            {t("propStarted")}{" "}
            {result.sessionId === undefined ? (
              item.title
            ) : (
              <StartedLink id={result.sessionId} title={item.title} />
            )}
          </span>
        ) : (
          <>
            {why !== null ? (
              <span className="err" role="alert">
                {why}
              </span>
            ) : (
              result === undefined &&
              proposal.appliedAt !== undefined &&
              !busy && <span className="sum">{t("propCutOff")}</span>
            )}
            <button
              type="button"
              className="btn primary sm"
              disabled={busy}
              onClick={onStart}
            >
              {result ? t("retry") : t("propVerb.session_create")}
            </button>
          </>
        )}
      </div>
    </>
  );
}

const DAY_MS = 86_400_000;

// Since is how long a session has been on the Done shelf.
function Since({ settledAt }: { settledAt: string }): ReactNode {
  const { t } = useTranslation("chat");
  const settled = Date.parse(settledAt);
  const days = Math.floor((useMinuteClock() - settled) / DAY_MS);
  const date = formatDate(new Date(settled));
  return (
    <span className="since">
      {days < 1
        ? t("propSince", { date })
        : t("propSinceDays", { date, n: formatNumber(days) })}
    </span>
  );
}

// ProposalCard is one proposal in the chat: its items, all checked, and one
// button applying the checked ones; once applied, what became of each.
export function ProposalCard({ call }: { call: ToolProposal }) {
  const { t } = useTranslation("chat");
  const chat = useChatState();
  const chatId = chat.chatId ?? "";
  const [proposal, setProposal] = useState<ChatProposal | null>(null);
  const [loadError, setLoadError] = useState(false);
  const [reload, setReload] = useState(0);
  const [unchecked, setUnchecked] = useState<ReadonlySet<string>>(
    () => new Set(),
  );
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<ErrorCode | null>(null);
  const live = useRef(true);
  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
    };
  }, []);

  useEffect(() => {
    let on = true;
    getChatProposal(chatId, call.proposalId).then(
      (p) => {
        if (on) setProposal(p);
      },
      () => {
        if (on) setLoadError(true);
      },
    );
    return () => {
      on = false;
    };
  }, [chatId, call.proposalId, reload]);

  const action = proposal?.action ?? call.action;
  const items = proposal?.items ?? [];
  const session = SESSION_ACTIONS.has(action);
  const idea = action.startsWith("idea_") ? " idea" : "";
  const projectOf = (id?: string) =>
    id === undefined ? undefined : chat.projects.find((p) => p.id === id);
  const ideaProject = projectOf(items[0]?.projectId);
  // The one session a session_create proposal starts, once it is loaded.
  const start: ChatProposalItem | undefined =
    action === "session_create" ? items[0] : undefined;
  const title =
    action === "idea_create"
      ? ideaProject
        ? t("propTitle.idea_create", { project: ideaProject.name })
        : t("propTitleNoProject")
      : start?.kind
        ? t(`propTitleSession.${start.kind}`)
        : t(`propTitle.${action}`);
  const count =
    action === "session_create"
      ? undefined
      : proposal
        ? items.length
        : call.count;
  const applied = proposal?.appliedAt !== undefined;
  const results = new Map<string, ChatProposalResult>(
    (proposal?.results ?? []).map((r) => [r.id, r]),
  );
  const chosen = items.filter((i) => !unchecked.has(i.id));
  const all = chosen.length === items.length;
  const none = chosen.length === 0;

  const toggle = (id: string) =>
    setUnchecked((s) => {
      const next = new Set(s);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  const toggleAll = () =>
    setUnchecked(all ? new Set(items.map((i) => i.id)) : new Set());

  const apply = async () => {
    if (!proposal || none || busy) return;
    setBusy(true);
    setError(null);
    try {
      const p = await applyChatProposal(
        chatId,
        proposal.id,
        chosen.map((i) => i.id),
      );
      if (live.current) setProposal(p);
    } catch (err) {
      // Applied already (another tab, a double click): the stored proposal
      // holds its results now. A conflict it was not applied for (a choice
      // no subset of its items) stays an error.
      let code = errorCode(err);
      if (err instanceof ApiError && err.status === 409) {
        try {
          const p = await getChatProposal(chatId, proposal.id);
          if (live.current) setProposal(p);
          if (p.appliedAt !== undefined) return;
        } catch (again) {
          code = errorCode(again);
        }
      }
      if (live.current) setError(code);
    } finally {
      if (live.current) setBusy(false);
    }
  };

  const okCount = (proposal?.results ?? []).filter((r) => r.ok).length;
  const failCount = (proposal?.results ?? []).length - okCount;
  const done = t(`propDone.${action}`);

  const row = (item: ChatProposalItem) => {
    const project = projectOf(item.projectId);
    const title = item.title || item.id;
    const settledAt = session
      ? chat.links.listed.get(item.id)?.settledAt
      : undefined;
    const parts = (linked: boolean) => (
      <>
        {project && session ? <ProjectBadge project={project} /> : null}
        {linked && session ? (
          <SessionOpen item={item} icon={false} />
        ) : (
          <span className="nm">{title}</span>
        )}
        {project && session ? <span className="pj">{project.name}</span> : null}
        {settledAt ? <Since settledAt={settledAt} /> : null}
      </>
    );
    if (!applied) {
      return (
        <li key={item.id} className="fc-prop-row">
          <label className={`fc-prop-it check${idea}`}>
            <input
              type="checkbox"
              checked={!unchecked.has(item.id)}
              disabled={busy}
              onChange={() => toggle(item.id)}
            />
            <span className="box" aria-hidden="true">
              <Icon name="check" />
            </span>
            {parts(false)}
          </label>
          {session && <SessionOpen item={item} icon />}
        </li>
      );
    }
    const r = results.get(item.id);
    const state =
      r === undefined
        ? proposal?.results.length
          ? "skip"
          : "wait"
        : r.ok
          ? "ok"
          : "fail";
    const why =
      state === "skip"
        ? t("propItemSkipped")
        : state === "fail"
          ? r?.code === "work_would_be_lost"
            ? t("propItemLost")
            : t("propItemFailed")
          : null;
    return (
      <li key={item.id} className={`fc-prop-it fc-prop-res ${state}${idea}`}>
        <span
          className="mark"
          role={state === "ok" || state === "fail" ? "img" : undefined}
          aria-label={
            state === "ok"
              ? t("propItemOk")
              : state === "fail"
                ? t("propItemFailed")
                : undefined
          }
        >
          {state === "ok" ? (
            <Icon name="check" />
          ) : state === "fail" ? (
            <Icon name="x" />
          ) : null}
        </span>
        <span className="grow">
          <span className="line">{parts(true)}</span>
          {why !== null && (
            <span
              className="why"
              title={r?.code ? t(r.code, { ns: "errors" }) : undefined}
            >
              {why}
            </span>
          )}
        </span>
      </li>
    );
  };

  return (
    <section className="fc-prop" aria-label={title}>
      <div className="fc-prop-head">
        <span className="t">{title}</span>
        {count !== undefined && (
          <span className="n">{formatNumber(count)}</span>
        )}
      </div>
      {proposal === null ? (
        loadError ? (
          <div className="fc-prop-msg err">
            <span>{t("propLoadFailed")}</span>
            <button
              type="button"
              className="btn sm ghost"
              onClick={() => {
                setLoadError(false);
                setReload((n) => n + 1);
              }}
            >
              {t("retry")}
            </button>
          </div>
        ) : (
          <div className="fc-prop-msg">{t("propLoading")}</div>
        )
      ) : start ? (
        <SessionStart
          proposal={proposal}
          item={start}
          busy={busy}
          error={error}
          onStart={() => void apply()}
        />
      ) : (
        <>
          {!applied && items.length > 1 && (
            <label className="fc-prop-all check">
              <input
                type="checkbox"
                checked={all}
                disabled={busy}
                ref={(el) => {
                  if (el) el.indeterminate = !all && !none;
                }}
                onChange={toggleAll}
              />
              <span className="box" aria-hidden="true">
                <Icon name="check" />
              </span>
              <span className="nm">{t("propAll")}</span>
            </label>
          )}
          <ul className="fc-prop-list">{items.map(row)}</ul>
          <div className="fc-prop-foot">
            {!applied ? (
              <button
                type="button"
                className="btn primary sm"
                disabled={none || busy}
                onClick={() => void apply()}
              >
                {t("propApply", {
                  verb: t(`propVerb.${action}`),
                  n: formatNumber(chosen.length),
                })}
              </button>
            ) : proposal.results.length === 0 ? (
              <>
                <span className="sum">{t("propPending")}</span>
                <button
                  type="button"
                  className="btn sm ghost"
                  onClick={() => setReload((n) => n + 1)}
                >
                  {t("propCheck")}
                </button>
              </>
            ) : (
              <span className="sum" role="status">
                {failCount === 0
                  ? t("propSummaryAll", { n: formatNumber(okCount), done })
                  : t("propSummarySome", {
                      ok: formatNumber(okCount),
                      failed: formatNumber(failCount),
                      done,
                    })}
              </span>
            )}
            {error !== null && (
              <span className="err" role="alert">
                {t(error, { ns: "errors" })}
              </span>
            )}
          </div>
        </>
      )}
    </section>
  );
}
