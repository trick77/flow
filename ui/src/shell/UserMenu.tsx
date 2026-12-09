import { useContext, useId } from "react";
import { useTranslation } from "react-i18next";

import { AccountContext } from "./AuthGate";
import { Icon } from "./Icon";
import { useMenu } from "./useMenu";

// initials are the avatar's letters: the first letter of the name's first two
// words ("Jan Saner" → "JS"), one for a one-word name. Words that do not start
// with a letter or digit are skipped ("Jan (admin)" → "J", "Jan - Ops" →
// "JO"), unless no word does: an emoji-only name still shows something.
function initials(name: string): string {
  const words = name.trim().split(/\s+/);
  const named = words.filter((w) => /^[\p{L}\p{N}]/u.test(w));
  return (named.length > 0 ? named : words)
    .slice(0, 2)
    .map((part) => [...part][0] ?? "")
    .join("")
    .toLocaleUpperCase("en-CH");
}

// UserMenu is the sidebar's foot: the owner's avatar, name and plan, and a
// menu with Projects, Settings, Usage, the server's log page and sign-out.
// projectsOpen, settingsOpen, usageOpen and logsOpen mark the item of the
// page shown. logUnseen puts the dot for unseen warnings on the Log item and,
// so it shows with the menu closed, on the avatar; the account button keeps
// its name and gets the unseen state as its description. In the rail
// (compact) only the avatar shows; it opens Settings, settingsOpen marks it
// (the rail has its own Projects, Usage and Log icons). Renders nothing
// outside AuthGate.
export function UserMenu({
  onOpenProjects,
  onOpenSettings,
  onOpenUsage,
  onOpenLogs,
  projectsOpen = false,
  settingsOpen = false,
  usageOpen = false,
  logsOpen = false,
  logUnseen = false,
  compact = false,
}: {
  onOpenProjects?: () => void;
  onOpenSettings?: () => void;
  onOpenUsage?: () => void;
  onOpenLogs?: () => void;
  projectsOpen?: boolean;
  settingsOpen?: boolean;
  usageOpen?: boolean;
  logsOpen?: boolean;
  logUnseen?: boolean;
  compact?: boolean;
}) {
  const account = useContext(AccountContext);
  const { t } = useTranslation("shell");
  const { open, setOpen, wrap, menu, button, onKeyDown } = useMenu();
  const unseenId = useId();

  if (!account) return null;
  const name = account.name;
  const unseen = logUnseen && onOpenLogs !== undefined;

  if (compact) {
    return (
      <div className="rail-col rail-foot">
        <button
          type="button"
          className="avatar"
          aria-label={t("account", { name })}
          aria-current={settingsOpen ? "page" : undefined}
          title={t("settings")}
          onClick={onOpenSettings}
        >
          {initials(name)}
        </button>
      </div>
    );
  }

  return (
    <div className="sb-foot user-wrap" ref={wrap} onKeyDown={onKeyDown}>
      <button
        ref={button}
        className="user-btn"
        type="button"
        aria-haspopup="menu"
        aria-expanded={open}
        aria-label={t("account", { name })}
        aria-describedby={unseen ? unseenId : undefined}
        onClick={() => setOpen((o) => !o)}
      >
        <span className="avatar" aria-hidden="true">
          {initials(name)}
          {unseen && <span className="log-dot" />}
        </span>
        <span className="user-meta">
          <span className="nm">{name}</span>
          <span className="sub">{t("plan")}</span>
        </span>
        <Icon name="chevUpDown" />
      </button>
      {unseen && (
        <span id={unseenId} className="sr-only">
          {t("logUnseen")}
        </span>
      )}
      {open && (
        <div className="pop user-pop" role="menu" ref={menu}>
          {onOpenProjects && (
            <button
              className="opt"
              type="button"
              role="menuitem"
              aria-current={projectsOpen ? "page" : undefined}
              onClick={() => {
                setOpen(false);
                onOpenProjects();
              }}
            >
              <Icon name="folder" />
              <span className="grow">{t("projects")}</span>
            </button>
          )}
          {onOpenSettings && (
            <button
              className="opt"
              type="button"
              role="menuitem"
              aria-current={settingsOpen ? "page" : undefined}
              onClick={() => {
                setOpen(false);
                onOpenSettings();
              }}
            >
              <Icon name="sliders" />
              <span className="grow">{t("settings")}</span>
            </button>
          )}
          {onOpenUsage && (
            <button
              className="opt"
              type="button"
              role="menuitem"
              aria-current={usageOpen ? "page" : undefined}
              onClick={() => {
                setOpen(false);
                onOpenUsage();
              }}
            >
              <Icon name="usage" />
              <span className="grow">{t("usage")}</span>
            </button>
          )}
          {onOpenLogs && (
            <button
              className="opt"
              type="button"
              role="menuitem"
              aria-current={logsOpen ? "page" : undefined}
              onClick={() => {
                setOpen(false);
                onOpenLogs();
              }}
            >
              <Icon name="list" />
              <span className="grow">{t("log")}</span>
              {unseen && (
                <span
                  className="log-dot"
                  role="img"
                  aria-label={t("logUnseen")}
                />
              )}
            </button>
          )}
          {(onOpenProjects || onOpenSettings || onOpenUsage || onOpenLogs) && (
            <div className="pop-sep" role="separator" />
          )}
          <button
            className="opt"
            type="button"
            role="menuitem"
            onClick={() => {
              setOpen(false);
              account.signOut();
            }}
          >
            <Icon name="signout" />
            <span className="grow">{t("signOut")}</span>
          </button>
        </div>
      )}
    </div>
  );
}
