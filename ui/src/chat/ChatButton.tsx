import { useId, useRef } from "react";
import { useTranslation } from "react-i18next";

import { Icon } from "../shell";
import { usePopup } from "../shell/useMenu";
import { ChatPanel } from "./ChatPanel";
import { useChat } from "./ChatProvider";
import "./chat.css";

// ChatButton: the speech-bubble icon last in every header, and (open) the
// Flow chat panel under it over the view. All its state is the provider's:
// exactly one header is mounted at a time, so there is exactly one panel.
export function ChatButton() {
  const { t } = useTranslation("chat");
  const chat = useChat();
  const [, setOpen, wrap] = usePopup({
    state: chat ? [chat.open, chat.setOpen] : undefined,
  });
  const button = useRef<HTMLButtonElement>(null);
  const panelId = useId();
  if (chat === null) return null;
  const open = chat.open;
  // Closing gives focus back to the icon: the Close button's and Escape's
  // way out, and the icon's own toggle.
  const close = () => {
    setOpen(false);
    button.current?.focus();
  };
  const onKeyDown = (e: React.KeyboardEvent) => {
    if (!open || e.key !== "Escape") return;
    e.preventDefault();
    close();
  };
  // Something wants the owner: an answer arrived, or one is being written.
  const dot = chat.chats.some((c) => c.running || c.unread);
  return (
    <div className="fc-wrap" ref={wrap} onKeyDown={onKeyDown}>
      <button
        ref={button}
        type="button"
        className="icon-btn"
        aria-label={t("button")}
        title={t("button")}
        aria-haspopup="dialog"
        aria-expanded={open}
        aria-controls={open ? panelId : undefined}
        onClick={() => (open ? close() : setOpen(true))}
      >
        <Icon name="chat" />
        {dot && <span className="fc-dot" />}
      </button>
      {open && <ChatPanel id={panelId} onClose={close} />}
    </div>
  );
}
