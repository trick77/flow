import { useMemo, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";

import { formatNumber } from "../i18n/format";
import { Icon } from "../shell/Icon";
import { ProjectBadge } from "../shell/ProjectBadge";
import {
  AssistantText,
  UserMessage,
  WorkingIndicator,
} from "../timeline/Cards";
import type { FoldItem, TimelineItem } from "../timeline/fold";
import { MarkdownExtras } from "../timeline/Markdown";
import { useChatState } from "./ChatProvider";
import { ProposalCard, toolProposals } from "./ProposalCard";
import { searchPlaces, searchSteps, type SearchPlace } from "./searchFold";
import { SESSION_ID, SessionCodeLink } from "./sessionLinks";

// A diagram the agent wrote beside its answer: a bare .svg file name of its
// chat directory, read back through the chat's file endpoint. Any other
// picture stays what Markdown makes of it (a link, or its alt text).
const BARE_SVG = /^[A-Za-z0-9._-]+\.svg$/;

// SearchLine is one turn's search step: which projects it looked at (Read,
// Grep, Glob calls), folded shut to one line. No hit counts: what was found
// is in the answer's Markdown.
function SearchLine({ item }: { item: FoldItem }) {
  const { t } = useTranslation("chat");
  const { projects } = useChatState();
  const [open, setOpen] = useState(true);
  const steps = useMemo(
    () => searchSteps(item.rows, projects),
    [item.rows, projects],
  );
  if (steps.length === 0) return null;
  const places = searchPlaces(steps);
  // "Searched N projects" counts the projects; the archive is listed among
  // them, but it is no project.
  const projectCount = places.filter((p) => p.kind === "project").length;
  const named = steps.filter((s) => s.place !== undefined);
  const now = named[named.length - 1]?.place;
  const placeName = (p: SearchPlace) =>
    p.kind === "project" ? (p.project?.name ?? "") : t("archive");
  return (
    <div className="fold fc-search">
      <button
        type="button"
        className="fold-btn fold-head"
        aria-expanded={open}
        onClick={() => setOpen((o) => !o)}
      >
        <span className="fold-step">
          <span className="verb">
            {item.running ? t("searchingVerb") : t("searchedVerb")}
          </span>
          {item.running
            ? now
              ? t("searchingProject", { project: placeName(now) })
              : ""
            : t("searchedProjects", {
                count: projectCount,
                n: formatNumber(projectCount),
              })}
        </span>
        <span className="chev" />
      </button>
      {open && (
        <div className="fold-body reveal">
          <ul className="fc-projs">
            {places.map((p) => (
              <li key={p.kind === "project" ? `p:${p.project?.id}` : "archive"}>
                {p.kind === "project" && p.project ? (
                  <ProjectBadge project={p.project} />
                ) : (
                  <Icon name="archive" className="fc-ar" />
                )}
                <span className="nm">{placeName(p)}</span>
              </li>
            ))}
          </ul>
          <ul className="fc-steps">
            {steps.map((s, i) => (
              <li key={i}>
                <span className="verb">{s.tool}</span>
                <span className="mono">{s.target}</span>
              </li>
            ))}
          </ul>
        </div>
      )}
    </div>
  );
}

// ChatTimeline is the chat itself: the questions as bubbles, each turn's
// search line, the answers. What the fold yields beyond those (plans,
// permissions, cards of a session's timeline) a chat has none of and is not
// rendered.
export function ChatTimeline() {
  const { t } = useTranslation("chat");
  const chat = useChatState();
  const extras = useMemo<MarkdownExtras>(
    () => ({
      // A session id in backticks becomes a link to the session.
      inlineCode: (text) =>
        SESSION_ID.test(text) ? <SessionCodeLink id={text} /> : undefined,
      image: (src, alt) => {
        const name = BARE_SVG.test(src) ? src : undefined;
        return name === undefined ? undefined : (
          <figure className="fc-fig">
            <img
              src={`/api/chats/${encodeURIComponent(chat.chatId ?? "")}/files/${encodeURIComponent(name)}`}
              alt={alt}
            />
          </figure>
        );
      },
    }),
    [chat.chatId],
  );
  const failure = (
    <div className="fc-fail" key="fail">
      <span>{t("answerFailed")}</span>
      <button
        type="button"
        className="btn sm ghost"
        disabled={chat.pending || chat.running}
        onClick={chat.retry}
      >
        {t("retry")}
      </button>
    </div>
  );
  const items = chat.folded.items;
  let lastUser = -1;
  items.forEach((item, i) => {
    if (item.type === "user") lastUser = i;
  });
  const rows: ReactNode[] = [];
  items.forEach((item, i) => {
    if (item.type === "user") {
      rows.push(<UserMessage key={item.key} item={item} />);
    } else if (item.type === "text") {
      rows.push(<AssistantText key={item.key} item={item} />);
    } else if (item.type === "fold") {
      rows.push(<SearchLine key={item.key} item={item} />);
      // A proposal the turn made: its card under the turn's search.
      for (const call of toolProposals(item.rows)) {
        rows.push(
          <ProposalCard
            key={`${chat.chatId ?? ""}:${call.proposalId}`}
            call={call}
          />,
        );
      }
    }
    // The failed answer is said under its question.
    if (i === lastUser && chat.failed) rows.push(failure);
  });
  if (lastUser < 0 && chat.failed) rows.push(failure);
  // While an answer is under way and no text streams: the dots, the turn's
  // clock and "Thinking". An answer often arrives as one block after a long
  // quiet: the wait shows here, not only on the Stop button.
  const last = items[items.length - 1] as TimelineItem | undefined;
  const streaming = last?.type === "text" && last.live;
  if (chat.waiting && !streaming) {
    rows.push(
      <WorkingIndicator
        key="working"
        thinking={chat.folded.thinking}
        startedAt={chat.folded.turnOpen ? chat.folded.turnStartedAt : undefined}
      />,
    );
  }
  return (
    <MarkdownExtras.Provider value={extras}>
      <div className="fc-tl">{rows}</div>
    </MarkdownExtras.Provider>
  );
}
