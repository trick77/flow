import type { ReactNode } from "react";
import { useTranslation } from "react-i18next";

import { sandboxBusy } from "../api";
import type { Sandbox } from "../api/types.gen";
import { ChatButton } from "../chat";
import { Icon, MenuButton, SandboxChip } from "../shell";
import "./pages.css";

// Page is the frame of Projects and Settings: a header with the way back to
// the session (when there is one) and the sandbox chip (when given), then
// the title, its lead and the page's own content in a scroll area that fades
// at its edges. A page under another one (a schedule's own) has the way up
// above its title (above) and a line over it (kicker).
export function Page({
  title,
  lead,
  action,
  above,
  kicker,
  onBack,
  sandbox,
  children,
}: {
  title: string;
  lead: ReactNode;
  action?: ReactNode;
  above?: ReactNode;
  kicker?: ReactNode;
  onBack?: () => void;
  // sandbox: the one sandbox's state, shown as the header chip.
  sandbox?: Sandbox;
  children: ReactNode;
}) {
  const { t } = useTranslation("shell");
  return (
    <section className="view" aria-label={title}>
      <header className="hdr">
        <MenuButton />
        {onBack && (
          <button type="button" className="btn sm ghost" onClick={onBack}>
            <Icon name="back" />
            {t("backToSession")}
          </button>
        )}
        <span className="hdr-spacer" />
        {sandbox && (
          <SandboxChip
            state={sandbox.state}
            busy={sandboxBusy(sandbox)}
            step={sandbox.step}
            stepRepo={sandbox.stepRepo}
          />
        )}
        <div className="hdr-icons">
          <ChatButton />
        </div>
      </header>
      <div className="pg-body">
        <div className="page">
          <div className="page-in">
            {above}
            <div className="page-top">
              <div className="page-head">
                {kicker}
                <h1 className="page-title">{title}</h1>
                <p className="page-lead">{lead}</p>
              </div>
              {action}
            </div>
            {children}
          </div>
        </div>
      </div>
    </section>
  );
}
