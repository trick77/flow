import { useCallback, useEffect, useRef } from "react";
import { useTranslation } from "react-i18next";

import { formatDate, formatTime } from "../i18n/format";
import { isComposingKey } from "../shell/composingKey";
import { Icon, type IconName } from "../shell/Icon";
import { useChatState } from "./ChatProvider";
import { ChatTimeline } from "./ChatTimeline";

// EmptyView: one line and what can be asked, as a plain list (no clicks).
function EmptyView() {
  const { t } = useTranslation("chat");
  const cans = [
    { key: "canProjects", sub: "canProjectsSub", icon: "repo" },
    { key: "canFlow", sub: "canFlowSub", icon: "help" },
    { key: "canState", sub: "canStateSub", icon: "system" },
    { key: "canDiagram", sub: "canDiagramSub", icon: "image" },
  ] as const satisfies readonly { key: string; sub: string; icon: IconName }[];
  return (
    <div className="fc-empty">
      <p className="fc-lead">{t("lead")}</p>
      <ul className="fc-can">
        {cans.map((c) => (
          <li key={c.key}>
            <Icon name={c.icon} />
            <span>
              {t(c.key)}
              <span className="d">{t(c.sub)}</span>
            </span>
          </li>
        ))}
      </ul>
    </div>
  );
}

// RecentList: the chats the server keeps (at most 5), newest first.
function RecentList() {
  const chat = useChatState();
  const { t } = useTranslation("chat");
  return (
    <div className="fc-recent">
      <button
        type="button"
        className="fc-new"
        onClick={() => chat.openChat(null)}
      >
        <span className="plus-disc" aria-hidden="true">
          <Icon name="plus" />
        </span>
        <span>{t("newChat")}</span>
      </button>
      <div className="pop-h">{t("recent")}</div>
      {chat.listError && (
        <div className="fc-fail" role="alert">
          <span>
            {t("listFailed")} {t(chat.listError, { ns: "errors" })}
          </span>
          <button
            type="button"
            className="btn sm ghost"
            onClick={chat.reloadList}
          >
            {t("retry")}
          </button>
        </div>
      )}
      {chat.chats.map((c) => {
        const current = c.id === chat.chatId;
        return (
          <button
            key={c.id}
            type="button"
            className="fc-row"
            aria-current={current ? "true" : undefined}
            onClick={() => chat.openChat(c.id)}
          >
            <span className="grow">
              <span className="t">{c.title}</span>
              <span className="d">
                {t("when", {
                  date: formatDate(new Date(c.updatedAt)),
                  time: formatTime(new Date(c.updatedAt)),
                })}
              </span>
            </span>
            {current && <span className="now">{t("open")}</span>}
          </button>
        );
      })}
      <p className="fc-kept">{t("kept")}</p>
    </div>
  );
}

// ChatPanel is the panel under the header's icon: its head (what it is and
// which chat), the body (the chat, the empty state or the recent list) and
// the foot (the question field).
export function ChatPanel({
  id,
  onClose,
}: {
  id: string;
  onClose: () => void;
}) {
  const chat = useChatState();
  const { t } = useTranslation("chat");
  const input = useRef<HTMLTextAreaElement>(null);
  const body = useRef<HTMLDivElement>(null);
  const content = useRef<HTMLDivElement>(null);
  const stick = useRef(true);
  const lastTop = useRef(0);

  const follow = useCallback(() => {
    const el = body.current;
    if (!el) return;
    if (stick.current) el.scrollTop = el.scrollHeight;
    lastTop.current = el.scrollTop;
  }, []);

  // Opening the panel puts the question in reach at once.
  useEffect(() => {
    if (chat.view !== "recent") input.current?.focus();
  }, [chat.view, chat.chatId]);

  // The field is disabled while a question is on its way (one at a time): it
  // comes back in reach when the request lands, unless the owner went
  // elsewhere meanwhile.
  useEffect(() => {
    if (chat.pending || chat.view === "recent") return;
    if (document.activeElement !== document.body) return;
    input.current?.focus();
  }, [chat.pending, chat.view]);

  // A chat switch shows its newest; then the body stays at the bottom while
  // the answer streams, unless the owner scrolled up.
  useEffect(() => {
    stick.current = true;
    follow();
  }, [chat.view, chat.chatId, follow]);
  useEffect(() => {
    follow();
  });
  // Streamed text grows by its own state, without a render of this component.
  useEffect(() => {
    if (!content.current || typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(follow);
    ro.observe(content.current);
    return () => ro.disconnect();
  }, [follow]);

  const onScroll = () => {
    const el = body.current;
    if (!el) return;
    // Only a scroll up lets go: the event of a scroll made by follow can come
    // after the content has grown again.
    if (el.scrollHeight - el.scrollTop - el.clientHeight < 24)
      stick.current = true;
    else if (el.scrollTop < lastTop.current) stick.current = false;
    lastTop.current = el.scrollTop;
  };

  const running = chat.running;
  return (
    <div className="fc-pop" id={id} role="dialog" aria-label={t("title")}>
      <div className="fc-head">
        <h2 className="fc-title">
          <span>{t("title")}</span>
          {(chat.view === "recent" || chat.chatId !== null) && (
            <>
              <span aria-hidden="true">&ensp;·&ensp;</span>
              <span className="fc-chat">
                {chat.view === "recent" ? t("recent") : chat.title}
              </span>
            </>
          )}
        </h2>
        <button
          type="button"
          className="icon-btn"
          aria-label={t("recent")}
          aria-pressed={chat.view === "recent"}
          title={t("recent")}
          onClick={() =>
            chat.setView((v) => (v === "recent" ? "chat" : "recent"))
          }
        >
          <Icon name="clock" />
        </button>
        <button
          type="button"
          className="icon-btn"
          aria-label={t("newChat")}
          title={t("newChat")}
          onClick={() => chat.openChat(null)}
        >
          <Icon name="plus" />
        </button>
        <button
          type="button"
          className="icon-btn"
          aria-label={t("close")}
          title={t("closeTitle")}
          onClick={onClose}
        >
          <Icon name="x" />
        </button>
      </div>
      <div className="fc-body" ref={body} onScroll={onScroll}>
        <div ref={content}>
          {chat.view === "recent" ? (
            <RecentList />
          ) : chat.chatId === null && !chat.pending ? (
            <EmptyView />
          ) : (
            <ChatTimeline />
          )}
        </div>
      </div>
      {chat.view !== "recent" && (
        <div className="fc-foot">
          {chat.error !== null && (
            <p className="fc-err">{t(chat.error, { ns: "errors" })}</p>
          )}
          <div className="fc-field">
            <textarea
              ref={input}
              rows={1}
              value={chat.draft}
              placeholder={t("placeholder")}
              aria-label={t("question")}
              disabled={chat.pending}
              onChange={(e) => chat.setDraft(e.target.value)}
              onKeyDown={(e) => {
                if (e.key !== "Enter" || e.shiftKey || isComposingKey(e))
                  return;
                e.preventDefault();
                // Nothing leaves while an answer runs (the server answers
                // with a conflict) or one question is on its way: the draft
                // stays.
                if (chat.running || chat.pending) return;
                chat.ask(chat.draft);
              }}
            />
            {/* Both buttons leave the focus in the field: on iOS a tap that
                takes it shuts the keyboard and shifts the page under the
                tap. */}
            {running ? (
              <button
                type="button"
                className="send"
                aria-label={t("stop")}
                title={t("stop")}
                onMouseDown={(e) => e.preventDefault()}
                onClick={chat.interrupt}
              >
                <Icon name="stop" />
              </button>
            ) : (
              <button
                type="button"
                className="send"
                aria-label={t("send")}
                title={t("send")}
                disabled={chat.draft.trim() === "" || chat.pending}
                onMouseDown={(e) => e.preventDefault()}
                onClick={() => chat.ask(chat.draft)}
              >
                <Icon name="arrowUp" />
              </button>
            )}
          </div>
        </div>
      )}
    </div>
  );
}
