import { useContext, useId } from "react";
import { useTranslation } from "react-i18next";

import { AccountContext } from "./AuthGate";
import { Icon } from "./Icon";
import { useMenu } from "./useMenu";

// Avatar is the owner's initial in a disc.
function initial(name: string): string {
  return [...name.trim()].slice(0, 1).join("").toLocaleUpperCase("en-CH");
}

// UserMenu is the sidebar's foot: the owner's avatar, name, role and the
// host Flow runs on, and a menu with Settings, the server's log page and
// sign-out. logsOpen marks the Log item as the page shown. logUnseen puts
// the dot for unseen warnings on the Log item and, so it shows with the menu
// closed, on the avatar; the account button keeps its name and gets the
// unseen state as its description. In the rail (compact) only the avatar
// shows; it opens Settings (the rail has its own Log icon). Renders nothing
// outside AuthGate.
export function UserMenu({
  onOpenSettings,
  onOpenLogs,
  logsOpen = false,
  logUnseen = false,
  compact = false,
}: {
  onOpenSettings?: () => void;
  onOpenLogs?: () => void;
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
  const host = window.location.host;
  const unseen = logUnseen && onOpenLogs !== undefined;

  if (compact) {
    return (
      <div className="rail-col rail-foot">
        <button
          type="button"
          className="avatar"
          aria-label={t("account", { name })}
          title={t("settings")}
          onClick={onOpenSettings}
        >
          {initial(name)}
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
          {initial(name)}
          {unseen && <span className="log-dot" />}
        </span>
        <span className="user-meta">
          <span className="nm">{name}</span>
          <span className="sub">
            {host ? t("ownerAt", { host }) : t("owner")}
          </span>
        </span>
        <Icon name="chevDown" />
      </button>
      {unseen && (
        <span id={unseenId} className="sr-only">
          {t("logUnseen")}
        </span>
      )}
      {open && (
        <div className="pop user-pop" role="menu" ref={menu}>
          {onOpenSettings && (
            <button
              className="opt"
              type="button"
              role="menuitem"
              onClick={() => {
                setOpen(false);
                onOpenSettings();
              }}
            >
              <Icon name="sliders" />
              <span className="grow">{t("settings")}</span>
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
