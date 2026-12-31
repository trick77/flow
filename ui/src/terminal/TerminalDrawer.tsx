import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { lazyPart, LoadFailed, useRetry } from "../lazyPage";
import { Icon } from "../shell/Icon";
import type { EmulatorFactory } from "./emulator";
import type { WebSocketCtor } from "./socket";
import "./terminal.css";
import type { TerminalPaneProps } from "./TerminalPane";

// A terminal the drawer shows. One per session for now; the drawer keeps a
// list so more can follow (slots on the server: s-<session>-<n>).
export interface TerminalTab {
  key: string;
  projectId: string;
  sessionId: string;
}

// The terminal emulator is large and most sessions never open it: the pane
// is a chunk of its own.
const TerminalPane = lazyPart<TerminalPaneProps>(
  () => import("./TerminalPane").then((m) => m.TerminalPane),
  PaneFailed,
);

// The drawer hides its pane, it does not unmount it: opening it again is what
// a page's mount is, a new try.
function PaneFailed({ open, label }: TerminalPaneProps) {
  const retry = useRetry();
  const wasOpen = useRef(open);
  useEffect(() => {
    if (open && !wasOpen.current) retry();
    wasOpen.current = open;
  }, [open, retry]);
  return (
    <div className="tdrawer" hidden={!open} role="region" aria-label={label}>
      <LoadFailed />
    </div>
  );
}

// TerminalDrawer is the drawer under the conversation. It mounts its terminal
// the first time it opens and stays mounted while hidden, so the content stays.
export function TerminalDrawer({
  tab,
  open,
  onClose,
  WebSocket,
  createEmulator,
}: {
  tab: TerminalTab;
  open: boolean;
  onClose: () => void;
  WebSocket?: WebSocketCtor;
  createEmulator?: EmulatorFactory;
}) {
  const { t } = useTranslation("terminal");
  const [opened, setOpened] = useState(open);
  if (open && !opened) setOpened(true);
  if (!opened) return null;
  return (
    <TerminalPane
      tab={tab}
      open={open}
      onClose={onClose}
      WebSocket={WebSocket}
      createEmulator={createEmulator}
      label={t("title")}
    />
  );
}

// TerminalToggle is the header button that shows and hides the drawer.
export function TerminalToggle({
  pressed,
  onToggle,
}: {
  pressed: boolean;
  onToggle: () => void;
}) {
  const { t } = useTranslation("terminal");
  return (
    <button
      type="button"
      className="icon-btn tdr-toggle"
      aria-label={t("toggle")}
      aria-pressed={pressed}
      title={t("title")}
      onClick={onToggle}
    >
      <Icon name="terminal" />
    </button>
  );
}
