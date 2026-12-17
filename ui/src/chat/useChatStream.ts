import { useEffect, useState } from "react";

import { streamChatEvents, type EventSourceCtor } from "../api";
import { emptyStream, reduceStream, type StreamState } from "../timeline/state";

interface Held {
  id: string;
  state: StreamState;
}

// useChatStream follows one chat's event stream while the provider holds that
// chat. The state is keyed by the chat id: what was folded for another chat is
// never handed on (a late frame of one left behind starts from nothing, never
// inside the next chat's state). A picked chat reads its log from the start;
// after a failure the stream reconnects from its last seq (openStream's own).
// Closing the provider closes the stream; with no chat there is nothing to
// hold and the caller reads emptyStream.
export function useChatStream(
  chatId: string | null,
  EventSource?: EventSourceCtor,
): StreamState {
  const [held, setHeld] = useState<Held | null>(null);
  useEffect(() => {
    if (chatId === null) return;
    return streamChatEvents(chatId, {
      EventSource,
      onEvent: (event) =>
        setHeld((cur) => {
          const base = cur && cur.id === chatId ? cur.state : emptyStream;
          return {
            id: chatId,
            state: reduceStream(base, { type: "event", event }),
          };
        }),
      onOpen: () =>
        setHeld((cur) => {
          const base = cur && cur.id === chatId ? cur.state : emptyStream;
          return { id: chatId, state: reduceStream(base, { type: "open" }) };
        }),
    });
  }, [chatId, EventSource]);
  return held !== null && held.id === chatId ? held.state : emptyStream;
}
