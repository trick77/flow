import { useCallback, useEffect, useMemo, useRef, useState } from "react";

import { errorCode, listChats } from "../api";
import type { AppEvent, Chat, ErrorCode } from "../api/types.gen";
import { useRetry } from "../egress/useEgressAsks";
import type { StreamFollower } from "../sidebar/useSessions";

// useChats keeps the Flow chats (at most 5, newest first): loaded on mount and
// on every (re)open of /api/events (it has no replay), reloaded whenever the
// stream says chats.updated (a create, a turn's end, a seen, an eviction).
// A failed load is tried again (useRetry).
// Only the newest of overlapping loads counts; a chat our own request created
// stays until a load that started after it says otherwise (the load that
// races a creation may not hold it yet and must not read as its eviction).
export interface ChatsState {
  chats: Chat[];
  // The first load has answered (with a list or an error).
  loaded: boolean;
  error: ErrorCode | null;
  reload: () => Promise<void>;
  // apply takes a chat an answer of ours returned; created: this request
  // made it.
  apply: (chat: Chat, created?: boolean) => void;
  // follower goes to useSessions: the app stream's frames and (re)opens.
  follower: StreamFollower;
}

export function useChats(): ChatsState {
  const [chats, setChats] = useState<Chat[]>([]);
  const [loaded, setLoaded] = useState(false);
  const [error, setError] = useState<ErrorCode | null>(null);
  const generation = useRef(0);
  // The loads started so far; each records the count when it began.
  const started = useRef(0);
  // Chats our own request made, with the load count when they were made.
  const fresh = useRef(new Map<string, number>());

  const retry = useRetry();

  const reload = useCallback(
    function load(): Promise<void> {
      const gen = ++generation.current;
      const at = ++started.current;
      retry.started();
      return listChats().then(
        (list) => {
          if (gen !== generation.current) return;
          retry.loaded();
          const listed = new Set(list.map((c) => c.id));
          for (const [id, madeAt] of [...fresh.current]) {
            // A load that started after the creation is what it answers for;
            // one listing the chat has taken it over.
            if (madeAt < at || listed.has(id)) fresh.current.delete(id);
          }
          setChats((prev) => {
            const merged = new Map(list.map((c) => [c.id, c]));
            const made: Chat[] = [];
            for (const [id, madeAt] of fresh.current) {
              if (madeAt < at || merged.has(id)) continue;
              const known = prev.find((c) => c.id === id);
              if (known) made.push(known);
            }
            return [...made.reverse(), ...merged.values()];
          });
          setError(null);
          setLoaded(true);
        },
        (err: unknown) => {
          if (gen !== generation.current) return;
          setError(errorCode(err));
          setLoaded(true);
          retry.failed(load);
        },
      );
    },
    [retry],
  );

  useEffect(() => {
    void reload();
  }, [reload]);

  const apply = useCallback((chat: Chat, created = false) => {
    if (created) fresh.current.set(chat.id, started.current);
    setChats((prev) => {
      const known = prev.find((c) => c.id === chat.id);
      // Evicted while its request was out.
      if (!known && !created) return prev;
      // An answer is no stream event: one that comes back after the stream
      // has shown a newer state must not set it back.
      if (known && Date.parse(chat.updatedAt) < Date.parse(known.updatedAt)) {
        return prev;
      }
      return [chat, ...prev.filter((c) => c.id !== chat.id)];
    });
  }, []);

  const follower = useMemo<StreamFollower>(
    () => ({
      onEvent: (e: AppEvent) => {
        if (e.kind === "chats.updated") void reload();
      },
      onOpen: () => void reload(),
    }),
    [reload],
  );

  return { chats, loaded, error, reload, apply, follower };
}
