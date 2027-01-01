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
  answerLost,
  askChat,
  createChat,
  errorCode,
  interruptChat,
  listChats,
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
import type { ChatsState } from "./useChats";
import { useChatStream } from "./useChatStream";

// What a chat's links need from the app: which sessions are listed (a link to
// one opens it in place) and how a session opens from anywhere.
interface ChatLinks {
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
  // The fold of the shown chat's stream.
  folded: Folded;
  // An answer is being produced.
  running: boolean;
  // The last turn failed.
  failed: boolean;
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

// Asked is a question as it was first sent: its chat (null: it starts one)
// and the stream's last seq, the chat's row and the chats listed then (null:
// the list was not loaded).
interface Asked {
  to: string | null;
  text: string;
  seq: number;
  row: Chat | undefined;
  known: ReadonlySet<string> | null;
}

// The server cuts a chat's title, its first question on one line, here.
const TITLE_RUNES = 80;

// holds says the chat took the question after all: one not listed before with
// the question as its title, or the chat asked, whose updatedAt only a
// question moves. A row that still ran then is no measure.
function holds(q: Asked, c: Chat): boolean {
  if (q.to === null) {
    const line = q.text.trim().split(/\s+/).join(" ");
    const title = [...line].slice(0, TITLE_RUNES).join("");
    return q.known !== null && !q.known.has(c.id) && c.title === title;
  }
  return (
    c.id === q.to &&
    q.row !== undefined &&
    !q.row.running &&
    Date.parse(c.updatedAt) > Date.parse(q.row.updatedAt)
  );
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
  // The question whose answer was lost: asked again, it is looked up first. A
  // question that lands and a chat picked end it.
  const lost = useRef<Asked | null>(null);
  const openChat = useCallback((id: string | null) => {
    picks.current++;
    lost.current = null;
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
      const before = lost.current;
      const again =
        before !== null && before.to === to && before.text === text
          ? before
          : null;
      const asked: Asked = again ?? {
        to,
        text,
        seq,
        row,
        known:
          loaded && listError === null
            ? new Set(chatList.map((c) => c.id))
            : null,
      };
      // request sends the question, unless a try before it landed: then it
      // brings the chat's row.
      const request = async <T,>(post: () => Promise<T>): Promise<T | Chat> => {
        const landed =
          again && (await listChats()).find((c) => holds(again, c));
        if (landed) return landed;
        try {
          return await post();
        } catch (err) {
          if (answerLost(err)) lost.current = asked;
          throw err;
        }
      };
      const fail = (err: unknown) => {
        setError(errorCode(err));
        done();
      };
      if (to === null) {
        // No chat yet: the question starts one and asks it at once.
        const at = picks.current;
        void request(() => createChat({ text })).then((c) => {
          lost.current = null;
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
      void request(() => askChat(to, { text })).then((landed) => {
        lost.current = null;
        setAskedAt({ chat: to, seq: asked.seq });
        // What the server's Ask writes to the row: the answer runs and the
        // last failure is over (it must not stand under the new question).
        // The stream's chats.updated brings the row back as it settles.
        if (landed) apply(landed);
        else if (row) apply({ ...row, running: true, failed: false });
        if (typed) setDraft("");
        done();
      }, fail);
    },
    [apply, chatList, loaded, listError],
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
      folded,
      running,
      failed,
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
      folded,
      running,
      failed,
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
