import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
  type Dispatch,
  type ReactNode,
  type SetStateAction,
} from "react";

import {
  askChat,
  createChat,
  errorCode,
  interruptChat,
  markChatSeen,
  type EventSourceCtor,
} from "../api";
import type {
  Chat,
  ErrorCode,
  Project,
  SessionSummary,
} from "../api/types.gen";
import { foldEvents, type Folded } from "../timeline/fold";
import type { StreamState } from "../timeline/state";
import type { ChatsState } from "./useChats";
import { useChatStream } from "./useChatStream";

// What a chat's links need from the app: which sessions are listed (a link to
// one opens it in place) and how a session opens from anywhere.
export interface ChatLinks {
  listed: ReadonlyMap<string, SessionSummary>;
  onSelect: (id: string) => void;
  openArchived: (target?: { query?: string; id?: string }) => void;
}

export interface ChatState {
  // The panel behind the header's icon.
  open: boolean;
  setOpen: Dispatch<SetStateAction<boolean>>;
  // The panel's body: a chat (or the empty state), or the recent list.
  view: "chat" | "recent";
  setView: Dispatch<SetStateAction<"chat" | "recent">>;
  // The chat shown; null: no chat yet (the empty state). Kept through a page
  // change and a closed panel: the stream runs on.
  chatId: string | null;
  openChat: (id: string | null) => void;
  chats: Chat[];
  // The chat list failed to load (an empty list is not "no chats");
  // reloadList asks again.
  listError: ErrorCode | null;
  reloadList: () => void;
  // The shown chat's title (its first question), empty while unknown.
  title: string;
  // The shown chat's stream, and its fold.
  stream: StreamState;
  folded: Folded;
  // An answer is being produced.
  running: boolean;
  // The last turn failed.
  failed: boolean;
  // The last question asked; what "Try again" asks again.
  lastQuestion: string;
  draft: string;
  setDraft: Dispatch<SetStateAction<string>>;
  // A question is on its way: nothing sends again until it lands.
  pending: boolean;
  // The owner waits for an answer: a question on its way, or one asked whose
  // turn has not ended yet.
  waiting: boolean;
  ask: (text: string) => void;
  retry: () => void;
  interrupt: () => void;
  // The last request that failed; shown as a line in the panel.
  error: ErrorCode | null;
  projects: Project[];
  links: ChatLinks;
}

const ChatContext = createContext<ChatState | null>(null);

// useChat is the chat panel's state; null (no provider): the button and the
// panel are not shown.
export function useChat(): ChatState | null {
  return useContext(ChatContext);
}

// useChatState is the chat panel's state, for parts of the panel itself.
export function useChatState(): ChatState {
  const chat = useContext(ChatContext);
  if (chat === null) throw new Error("chat: outside ChatProvider");
  return chat;
}

// ChatProvider holds the Flow chat: the panel's open state, the chat shown,
// its stream and the chat list. At app level: a page change and a closed
// panel lose neither the chat nor its stream. The chat list itself is fed in
// (useChats): its follower joins the app stream where useSessions runs.
export function ChatProvider({
  chats: list,
  listed,
  projects,
  onSelect,
  openArchived,
  EventSource,
  children,
}: {
  chats: ChatsState;
  listed: ReadonlyMap<string, SessionSummary>;
  projects: Project[];
  onSelect: (id: string) => void;
  openArchived: (target?: { query?: string; id?: string }) => void;
  EventSource?: EventSourceCtor;
  children: ReactNode;
}) {
  const [open, setOpen] = useState(false);
  const [view, setView] = useState<"chat" | "recent">("chat");
  const [picked, setPicked] = useState<string | null>(null);
  const [draft, setDraft] = useState("");
  const [error, setError] = useState<ErrorCode | null>(null);
  // One question on its way at a time: a second Enter or click while the
  // request is out must not make two chats or a conflict (the host takes its
  // seconds to start). The flag is a ref as well: two sends in one tick read
  // the state of before.
  const [pending, setPending] = useState(false);
  const pendingRef = useRef(false);
  // The last question asked from here: its chat and the stream's last seq
  // when it was sent.
  const [askedAt, setAskedAt] = useState<{ chat: string; seq: number } | null>(
    null,
  );
  const { chats: chatList, loaded, apply, error: listError } = list;
  const reloadChats = list.reload;
  const reloadList = useCallback(() => void reloadChats(), [reloadChats]);
  // The chat shown: the picked one as long as the list holds it. One the
  // server evicted while it was open is gone: the panel falls back to the
  // empty state and the stream closes with its chat id. One our own request
  // made counts as held from the moment it is picked (useChats keeps it).
  const chatId =
    picked !== null && (!loaded || chatList.some((c) => c.id === picked))
      ? picked
      : null;
  const stream = useChatStream(chatId, EventSource);
  const folded = useMemo(() => foldEvents(stream), [stream]);
  const entry = chatList.find((c) => c.id === chatId);

  // The last turn's outcome: error or lost read as a failed answer. Only the
  // question last asked has one (a failure before it belongs to an older
  // question), and none is read while a turn runs.
  const outcome = useMemo(() => {
    if (folded.turnOpen) return undefined;
    for (let i = folded.items.length - 1; i >= 0; i--) {
      const item = folded.items[i];
      if (item.type === "user") return undefined;
      if (item.type === "fold" && item.outcome !== undefined)
        return item.outcome;
    }
    return undefined;
  }, [folded]);
  const lastQuestion = useMemo(() => {
    for (let i = folded.items.length - 1; i >= 0; i--) {
      const item = folded.items[i];
      if (item.type === "user") return item.text;
    }
    return "";
  }, [folded]);
  // What the row says of the chat, once the list holds it: a host that died
  // mid-answer writes no turn.ended and leaves the fold open, while its row
  // says the answer is over. Only a chat the list does not hold yet (one just
  // created) is read from the stream's open turn.
  const running = entry ? entry.running === true : folded.turnOpen;
  // No failure stands while the next answer is being produced: the question
  // on screen is the one being answered, what failed before is not the news.
  const failed =
    !running &&
    !pending &&
    (entry?.failed === true || outcome === "error" || outcome === "lost");
  // Waiting ends with a turn.ended after the last question: the one on the
  // stream, or the one asked (stream position at the ask) before the stream
  // brings it back. The row's running lags behind the stream both ways: it
  // turns true at the ask before the question shows, and stays true after
  // the turn ended until chats.updated.
  const marks = useMemo(() => {
    let user = 0;
    let ended = 0;
    for (const e of stream.events) {
      if (e.seq === undefined) continue;
      if (e.kind === "message.user") user = e.seq;
      else if (e.kind === "turn.ended") ended = e.seq;
    }
    return { user, ended };
  }, [stream.events]);
  const askedHere = askedAt !== null && askedAt.chat === chatId;
  const over = marks.ended > Math.max(marks.user, askedHere ? askedAt.seq : 0);
  const waiting = pending || (!over && (running || (askedHere && !failed)));

  // A chat the list no longer holds is gone (evicted): shown above as the
  // empty state, its stream closed.

  // Seen: while the panel shows a chat, each arrival of an answer (or a
  // failure) is marked at once; so is an unread chat the panel opens on. Not
  // while the panel is closed. A try that failed is forgotten, so the next
  // change of the chat (or the next open) marks it again.
  const seenKey =
    entry && entry.unread ? `${entry.id}:${entry.updatedAt}` : null;
  const seenLast = useRef<string | null>(null);
  useEffect(() => {
    if (!open || view !== "chat" || entry === undefined || seenKey === null) {
      return;
    }
    if (seenLast.current === seenKey) return;
    seenLast.current = seenKey;
    const shown = entry;
    void markChatSeen(shown.id).then(
      () => apply({ ...shown, unread: false }),
      () => {
        if (seenLast.current === seenKey) seenLast.current = null;
      },
    );
  }, [open, view, entry, seenKey, apply]);

  // Counts the owner's picks: a chat made meanwhile must not take the panel
  // back from one picked while its request was out.
  const picks = useRef(0);
  const openChat = useCallback((id: string | null) => {
    picks.current++;
    setPicked(id);
    setView("chat");
    setError(null);
  }, []);

  // seq: the stream's last seq when the question is asked. typed: the text is
  // the draft, which goes once the question landed; a retry leaves the draft.
  const send = useCallback(
    (
      text: string,
      to: string | null,
      row: Chat | undefined,
      seq: number,
      typed: boolean,
    ) => {
      if (pendingRef.current) return;
      pendingRef.current = true;
      setPending(true);
      setError(null);
      const done = () => {
        pendingRef.current = false;
        setPending(false);
      };
      const fail = (err: unknown) => {
        setError(errorCode(err));
        done();
      };
      if (to === null) {
        // No chat yet: the question starts one and asks it at once.
        const at = picks.current;
        void createChat({ text }).then((c) => {
          setAskedAt({ chat: c.id, seq: 0 });
          apply(c, true);
          if (picks.current === at) {
            setPicked(c.id);
            setView("chat");
          }
          if (typed) setDraft("");
          done();
        }, fail);
        return;
      }
      void askChat(to, { text }).then(() => {
        setAskedAt({ chat: to, seq });
        // What the server's Ask writes to the row: the answer runs and the
        // last failure is over (it must not stand under the new question).
        // The stream's chats.updated brings the row back as it settles.
        if (row) apply({ ...row, running: true, failed: false });
        if (typed) setDraft("");
        done();
      }, fail);
    },
    [apply],
  );

  const ask = useCallback(
    (text: string) => {
      const q = text.trim();
      if (q === "") return;
      send(q, chatId, entry, stream.lastSeq, true);
    },
    [chatId, entry, send, stream.lastSeq],
  );

  const retry = useCallback(() => {
    if (chatId === null || lastQuestion === "") return;
    // No second asking while one is on its way or an answer runs (the server
    // answers with a conflict).
    if (running || pendingRef.current) return;
    send(lastQuestion, chatId, entry, stream.lastSeq, false);
  }, [chatId, entry, lastQuestion, running, send, stream.lastSeq]);

  const interrupt = useCallback(() => {
    if (chatId === null) return;
    void interruptChat(chatId).catch((err: unknown) =>
      setError(errorCode(err)),
    );
  }, [chatId]);

  const links = useMemo<ChatLinks>(
    () => ({ listed, onSelect, openArchived }),
    [listed, onSelect, openArchived],
  );
  const value = useMemo<ChatState>(
    () => ({
      open,
      setOpen,
      view,
      setView,
      chatId,
      openChat,
      chats: chatList,
      listError,
      reloadList,
      title: entry?.title ?? "",
      stream,
      folded,
      running,
      failed,
      lastQuestion,
      draft,
      setDraft,
      pending,
      waiting,
      ask,
      retry,
      interrupt,
      error,
      projects,
      links,
    }),
    [
      open,
      view,
      chatId,
      openChat,
      chatList,
      listError,
      reloadList,
      entry,
      stream,
      folded,
      running,
      failed,
      lastQuestion,
      draft,
      pending,
      waiting,
      ask,
      retry,
      interrupt,
      error,
      projects,
      links,
    ],
  );
  return <ChatContext.Provider value={value}>{children}</ChatContext.Provider>;
}
