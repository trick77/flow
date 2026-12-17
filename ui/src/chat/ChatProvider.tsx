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
  const { chats: chatList, loaded, apply } = list;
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

  // The last turn's outcome: error or lost read as a failed answer.
  const outcome = useMemo(() => {
    for (let i = folded.items.length - 1; i >= 0; i--) {
      const item = folded.items[i];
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
  const running = entry?.running === true || folded.turnOpen;
  const failed =
    entry?.failed === true || outcome === "error" || outcome === "lost";

  // A chat the list no longer holds is gone (evicted): shown above as the
  // empty state, its stream closed.

  // Seen: while the panel shows a chat, each arrival of an answer (or a
  // failure) is marked at once; so is an unread chat the panel opens on. Not
  // while the panel is closed.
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
      () => undefined,
    );
  }, [open, view, entry, seenKey, apply]);

  const openChat = useCallback((id: string | null) => {
    setPicked(id);
    setView("chat");
    setError(null);
  }, []);

  const ask = useCallback(
    (text: string) => {
      const q = text.trim();
      if (q === "") return;
      setError(null);
      if (chatId === null) {
        // No chat yet: the question starts one and asks it at once.
        void createChat({ text: q }).then(
          (c) => {
            apply(c, true);
            setPicked(c.id);
            setView("chat");
            setDraft("");
          },
          (err: unknown) => setError(errorCode(err)),
        );
        return;
      }
      void askChat(chatId, { text: q }).then(
        () => setDraft(""),
        (err: unknown) => setError(errorCode(err)),
      );
    },
    [chatId, apply],
  );

  const retry = useCallback(() => {
    if (chatId === null || lastQuestion === "") return;
    setError(null);
    void askChat(chatId, { text: lastQuestion }).catch((err: unknown) =>
      setError(errorCode(err)),
    );
  }, [chatId, lastQuestion]);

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
      title: entry?.title ?? "",
      stream,
      folded,
      running,
      failed,
      lastQuestion,
      draft,
      setDraft,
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
      entry,
      stream,
      folded,
      running,
      failed,
      lastQuestion,
      draft,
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
